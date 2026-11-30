package auth

import (
	"errors"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestDummyPasswordHashIsRealBcryptHash(t *testing.T) {
	cost, err := bcrypt.Cost([]byte(dummyPasswordHash))
	if err != nil {
		t.Fatalf("dummy hash is not a valid bcrypt hash: %v", err)
	}
	if cost != bcrypt.DefaultCost {
		t.Fatalf("dummy hash cost = %d, want %d", cost, bcrypt.DefaultCost)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(dummyPasswordHash), []byte("anything")); !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		t.Fatalf("dummy comparison = %v, want a real (slow) mismatch", err)
	}
}

func TestAuthenticateUnknownUserCostsLikeWrongPassword(t *testing.T) {
	s := totpTestStore(t, "test-secret-1234567890")
	mustUser(t, s, "known")

	const rounds = 3
	var unknown, wrong time.Duration
	for i := 0; i < rounds; i++ {
		start := time.Now()
		if id, err := s.Authenticate("missing", "password123"); id != 0 || !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("unknown user: id=%d err=%v", id, err)
		}
		unknown += time.Since(start)

		start = time.Now()
		if id, err := s.Authenticate("known", "wrong-password"); id != 0 || !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("wrong password: id=%d err=%v", id, err)
		}
		wrong += time.Since(start)
	}
	if wrong < 20*time.Millisecond {
		t.Skipf("bcrypt too fast to compare timings reliably (%v)", wrong)
	}
	if unknown*2 < wrong {
		t.Fatalf("unknown user took %v vs wrong password %v - lookup miss is skipping bcrypt", unknown, wrong)
	}
}
