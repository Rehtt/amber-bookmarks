-- Keep the original URL across a crash so recovery can refund a stale attempt.
ALTER TABLE jobs ADD COLUMN capture_url TEXT;
