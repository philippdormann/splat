-- Web Vitals measurements captured on transaction events (millisecond
-- values for LCP/INP/FCP/TTFB, unitless for CLS). NULL when the SDK did
-- not report them.
ALTER TABLE transactions ADD COLUMN lcp_ms REAL;
ALTER TABLE transactions ADD COLUMN inp_ms REAL;
ALTER TABLE transactions ADD COLUMN cls REAL;
ALTER TABLE transactions ADD COLUMN fcp_ms REAL;
ALTER TABLE transactions ADD COLUMN ttfb_ms REAL;