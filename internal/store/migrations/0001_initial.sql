-- HookRelay initial schema. See docs/database.md for the entity diagram.

CREATE TABLE users (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email         text        NOT NULL CHECK (length(email) BETWEEN 3 AND 254),
    name          text        NOT NULL DEFAULT '' CHECK (length(name) <= 100),
    role          text        NOT NULL CHECK (role IN ('admin', 'viewer')),
    password_hash text        NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz
);
CREATE UNIQUE INDEX users_email_key ON users (lower(email));

-- Only a SHA-256 hash of each session token is stored.
CREATE TABLE sessions (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id      bigint      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash   bytea       NOT NULL UNIQUE,
    csrf_token   text        NOT NULL,
    ip           text        NOT NULL DEFAULT '',
    user_agent   text        NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL
);
CREATE INDEX sessions_user_id_idx ON sessions (user_id);
CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);

CREATE TABLE api_tokens (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id      bigint      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name         text        NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    prefix       text        NOT NULL,
    token_hash   bytea       NOT NULL UNIQUE,
    scope        text        NOT NULL CHECK (scope IN ('admin', 'viewer')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    expires_at   timestamptz
);
CREATE INDEX api_tokens_user_id_idx ON api_tokens (user_id);

-- Signing secrets are encrypted with AES-256-GCM by the application.
CREATE TABLE sources (
    id                         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name                       text        NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    description                text        NOT NULL DEFAULT '',
    ingest_token               text        NOT NULL UNIQUE,
    signature_mode             text        NOT NULL CHECK (signature_mode IN ('hookrelay', 'hmac_sha256', 'none')),
    signature_header           text        NOT NULL,
    idempotency_header         text        NOT NULL,
    secret_ciphertext          bytea       NOT NULL,
    secret_hint                text        NOT NULL,
    secret_rotated_at          timestamptz NOT NULL DEFAULT now(),
    previous_secret_ciphertext bytea,
    previous_secret_expires_at timestamptz,
    enabled                    boolean     NOT NULL DEFAULT true,
    created_at                 timestamptz NOT NULL DEFAULT now(),
    updated_at                 timestamptz NOT NULL DEFAULT now(),
    CHECK ((previous_secret_ciphertext IS NULL) = (previous_secret_expires_at IS NULL))
);
CREATE UNIQUE INDEX sources_name_key ON sources (lower(name));

CREATE TABLE destinations (
    id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name               text        NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    url                text        NOT NULL CHECK (url ~ '^https?://'),
    description        text        NOT NULL DEFAULT '',
    enabled            boolean     NOT NULL DEFAULT true,
    timeout_ms         integer     NOT NULL CHECK (timeout_ms BETWEEN 1000 AND 60000),
    max_attempts       integer     NOT NULL CHECK (max_attempts BETWEEN 1 AND 50),
    initial_backoff_ms integer     NOT NULL CHECK (initial_backoff_ms >= 1000),
    max_backoff_ms     integer     NOT NULL CHECK (max_backoff_ms BETWEEN initial_backoff_ms AND 86400000),
    max_in_flight      integer     NOT NULL CHECK (max_in_flight BETWEEN 1 AND 64),
    header_names       text[]      NOT NULL DEFAULT '{}',
    headers_ciphertext bytea,
    secret_ciphertext  bytea       NOT NULL,
    secret_hint        text        NOT NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX destinations_name_key ON destinations (lower(name));

CREATE TABLE source_destinations (
    source_id      bigint      NOT NULL REFERENCES sources (id) ON DELETE CASCADE,
    destination_id bigint      NOT NULL REFERENCES destinations (id) ON DELETE CASCADE,
    created_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source_id, destination_id)
);
CREATE INDEX source_destinations_destination_idx ON source_destinations (destination_id);

CREATE TABLE events (
    id              text        PRIMARY KEY,
    source_id       bigint      NOT NULL REFERENCES sources (id) ON DELETE CASCADE,
    idempotency_key text CHECK (length(idempotency_key) BETWEEN 1 AND 255),
    method          text        NOT NULL,
    content_type    text        NOT NULL DEFAULT '',
    headers         jsonb       NOT NULL DEFAULT '{}',
    body            bytea       NOT NULL,
    body_size       integer     NOT NULL,
    remote_addr     text        NOT NULL DEFAULT '',
    received_at     timestamptz NOT NULL DEFAULT now()
);
-- Idempotency: one event per (source, key).
CREATE UNIQUE INDEX events_source_idempotency_key ON events (source_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX events_source_received_idx ON events (source_id, received_at DESC);
CREATE INDEX events_received_idx ON events (received_at DESC);

-- A manual replay request. Each replay creates a new delivery that points
-- back here; original deliveries and their attempts are never modified.
CREATE TABLE replays (
    id                   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id             text        NOT NULL REFERENCES events (id) ON DELETE CASCADE,
    destination_id       bigint      NOT NULL REFERENCES destinations (id) ON DELETE CASCADE,
    original_delivery_id text,
    requested_by         bigint      REFERENCES users (id) ON DELETE SET NULL,
    reason               text        NOT NULL DEFAULT '' CHECK (length(reason) <= 500),
    created_at           timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX replays_event_idx ON replays (event_id);

CREATE TABLE deliveries (
    id               text        PRIMARY KEY,
    event_id         text        NOT NULL REFERENCES events (id) ON DELETE CASCADE,
    destination_id   bigint      NOT NULL REFERENCES destinations (id) ON DELETE CASCADE,
    status           text        NOT NULL CHECK (status IN ('pending', 'processing', 'retrying', 'succeeded', 'failed')),
    attempt_count    integer     NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    max_attempts     integer     NOT NULL CHECK (max_attempts >= 1),
    next_attempt_at  timestamptz,
    locked_by        text,
    locked_until     timestamptz,
    last_status_code integer,
    last_error       text        NOT NULL DEFAULT '',
    last_duration_ms integer,
    replay_id        bigint REFERENCES replays (id) ON DELETE SET NULL,
    replay_of        text REFERENCES deliveries (id) ON DELETE SET NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    completed_at     timestamptz,
    CHECK (status <> 'processing' OR (locked_by IS NOT NULL AND locked_until IS NOT NULL)),
    CHECK (status NOT IN ('pending', 'retrying') OR next_attempt_at IS NOT NULL),
    CHECK (status NOT IN ('succeeded', 'failed') OR completed_at IS NOT NULL)
);
ALTER TABLE replays
    ADD CONSTRAINT replays_original_delivery_fk FOREIGN KEY (original_delivery_id) REFERENCES deliveries (id) ON DELETE SET NULL;

-- The work queue: claimable deliveries ordered by due time.
CREATE INDEX deliveries_ready_idx ON deliveries (next_attempt_at) WHERE status IN ('pending', 'retrying');
-- Lease expiry scan for crash recovery.
CREATE INDEX deliveries_processing_idx ON deliveries (locked_until) WHERE status = 'processing';
CREATE INDEX deliveries_event_idx ON deliveries (event_id);
CREATE INDEX deliveries_replay_of_idx ON deliveries (replay_of) WHERE replay_of IS NOT NULL;
CREATE INDEX deliveries_destination_created_idx ON deliveries (destination_id, created_at DESC);
CREATE INDEX deliveries_status_created_idx ON deliveries (status, created_at DESC);
CREATE INDEX deliveries_created_idx ON deliveries (created_at DESC);
CREATE INDEX deliveries_completed_idx ON deliveries (completed_at DESC) WHERE completed_at IS NOT NULL;

CREATE TABLE delivery_attempts (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    delivery_id      text        NOT NULL REFERENCES deliveries (id) ON DELETE CASCADE,
    attempt_number   integer     NOT NULL CHECK (attempt_number >= 1),
    started_at       timestamptz NOT NULL,
    duration_ms      integer     NOT NULL CHECK (duration_ms >= 0),
    status_code      integer,
    error            text        NOT NULL DEFAULT '',
    response_headers jsonb       NOT NULL DEFAULT '{}',
    response_body    text        NOT NULL DEFAULT '',
    retryable        boolean     NOT NULL DEFAULT false,
    worker           text        NOT NULL DEFAULT '',
    UNIQUE (delivery_id, attempt_number)
);
CREATE INDEX delivery_attempts_started_idx ON delivery_attempts (started_at DESC);
