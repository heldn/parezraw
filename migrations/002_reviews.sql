-- Community reviews for cataloged works.
--
-- Reviews are weighted by the reviewer's role (admin > moderator > helper)
-- and by the number of their previously approved reviews, so trusted
-- contributors have more influence than brand-new accounts. Approved reviews
-- are averaged into the work's official flags.

ALTER TABLE users DROP CONSTRAINT IF EXISTS users_role_check;
ALTER TABLE users ADD CONSTRAINT users_role_check
    CHECK (role IN ('helper', 'moderator', 'admin'));

ALTER TABLE users ADD COLUMN IF NOT EXISTS approved_reviews INT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS work_reviews (
    id            BIGSERIAL PRIMARY KEY,
    work_id       BIGINT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    user_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    flags         JSONB NOT NULL DEFAULT '{}'::jsonb,
    note          TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
    -- ever_approved prevents re-approving an edited review from inflating trust.
    ever_approved BOOLEAN NOT NULL DEFAULT FALSE,
    reviewed_by   BIGINT REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at   TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (work_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_work_reviews_status_created
    ON work_reviews (status, created_at);
CREATE INDEX IF NOT EXISTS idx_work_reviews_work_status
    ON work_reviews (work_id, status);
