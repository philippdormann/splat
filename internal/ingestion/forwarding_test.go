package ingestion

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/events"
	"github.com/philippdormann/splat/internal/forwarding"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/projects"
)

// A stalled remote must not delay the SDK's response or local persistence:
// the handler only enqueues a bounded job for a background worker.
func TestEnvelopeIngestionDoesNotWaitForRelay(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "forward.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	projectStore := projects.NewStore(db)
	p, err := projectStore.Create("Demo", "demo", "production", "go", 0)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(discard{}, nil))
	issueStore := issues.NewStore(db)
	eventStore := events.NewStore(db)

	releaseCh := make(chan struct{})
	received := make(chan struct{}, 1)
	var once sync.Once
	release := func() { once.Do(func() { close(releaseCh) }) }
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		received <- struct{}{}
		<-releaseCh
		w.WriteHeader(http.StatusOK)
	}))
	defer remote.Close()

	store := forwarding.NewStore(db, "test-session-secret-32-bytes-minimum!!", true)
	dsn := strings.Replace(remote.URL, "://", "://targetkey@", 1) + "/99"
	if err := store.Save(p.ID, dsn); err != nil {
		t.Fatalf("save DSN: %v", err)
	}
	relay := forwarding.NewRelay(store, logger, nil)
	relay.Start()
	t.Cleanup(func() { release(); relay.Close() })
	defer release()

	h := &Handler{
		Projects:      projectStore,
		Issues:        issueStore,
		Events:        eventStore,
		Notifications: notifications.NewStore(db, logger, "test-session-secret-32-bytes-minimum!!"),
		Forwarder:     relay,
		Logger:        logger,
		PublicURL:     "http://localhost:8080",
	}
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	eventID := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	body := djangoLikeEnvelope(eventID, p.PublicKey)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(string(body)))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post envelope: %v", err)
	}
	elapsed := time.Since(start)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("ingestion waited %s for the stalled relay", elapsed)
	}
	if _, err := eventStore.Get(eventID); err != nil {
		t.Errorf("local event was not stored: %v", err)
	}

	release()
	select {
	case <-received:
	case <-time.After(3 * time.Second):
		t.Fatal("relay never contacted the remote")
	}
}
