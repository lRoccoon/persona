-- The reserved empty operation is the conversation revision lock. Clients must
-- supply a nonempty operation ID. Only receipts expire, never the watermark.
CREATE TABLE assistant_message_reaction_ops (
    machine_id text NOT NULL,
    session_id text NOT NULL,
    op_id text NOT NULL,
    revision bigint NOT NULL DEFAULT 0,
    invalidate boolean NOT NULL DEFAULT false,
    request_hash bytea,
    response bytea,
    expires_at timestamptz,
    item_id text NOT NULL DEFAULT '',
    source_machine text NOT NULL DEFAULT '',
    source_session text NOT NULL DEFAULT '',
    source_item text NOT NULL DEFAULT '',
    source_digest text NOT NULL DEFAULT '',
    PRIMARY KEY (machine_id,session_id,op_id),
    CHECK ((op_id = '' AND expires_at IS NULL) OR
           (op_id <> '' AND expires_at IS NOT NULL AND request_hash IS NOT NULL AND response IS NOT NULL))
);
CREATE INDEX reaction_invalidations ON assistant_message_reaction_ops(machine_id, session_id) WHERE invalidate;
CREATE INDEX reaction_ops_source ON assistant_message_reaction_ops(source_machine,source_session,source_item);
CREATE INDEX reaction_ops_expiry ON assistant_message_reaction_ops(expires_at) WHERE expires_at IS NOT NULL;

CREATE TABLE assistant_message_reactions (
    machine_id text NOT NULL,
    session_id text NOT NULL,
    history text NOT NULL,
    item_id text NOT NULL,
    actor text NOT NULL CHECK (actor IN ('owner','assistant')),
    reaction_key text NOT NULL CHECK (reaction_key IN ('thumbs_up','ok','get','done','plus1','no','kiss','minus1','thumbs_down','heart','joy','clap','thanks','yes','finger_heart')),
    fingerprint text NOT NULL,
    revision bigint NOT NULL,
    source_machine text NOT NULL,
    source_session text NOT NULL,
    source_item text NOT NULL,
    source_digest text NOT NULL,
    PRIMARY KEY (machine_id,session_id,item_id,actor)
);
CREATE INDEX reaction_source ON assistant_message_reactions(source_machine,source_session,source_item);

CREATE TABLE assistant_message_reaction_deliveries (
    machine_id text NOT NULL,
    session_id text NOT NULL,
    item_id text NOT NULL,
    actor text NOT NULL DEFAULT 'owner' CHECK (actor='owner'),
    revision bigint NOT NULL,
    not_before timestamptz NOT NULL,
    claim_token text NOT NULL DEFAULT '',
    claim_until timestamptz,
    PRIMARY KEY (machine_id,session_id,item_id),
    FOREIGN KEY (machine_id,session_id,item_id,actor) REFERENCES assistant_message_reactions ON DELETE CASCADE
);
CREATE INDEX reaction_ready ON assistant_message_reaction_deliveries(not_before);

-- A later click must never replace a sent turn or its delivery identity.
CREATE TABLE assistant_message_reaction_turns (
    once_id text PRIMARY KEY,
    machine_id text NOT NULL,
    session_id text NOT NULL,
    history text NOT NULL,
    item_id text NOT NULL,
    revision bigint NOT NULL,
    body text NOT NULL,
    owner_input text NOT NULL DEFAULT '',
    started_at timestamptz NOT NULL DEFAULT now(),
    checked_at timestamptz NOT NULL DEFAULT now(),
    confirmed boolean NOT NULL DEFAULT false,
    promoted boolean NOT NULL DEFAULT false,
    silent_closed boolean NOT NULL DEFAULT false,
    CHECK (NOT (promoted AND silent_closed)),
    UNIQUE (machine_id,session_id,revision)
);
CREATE INDEX reaction_unconfirmed ON assistant_message_reaction_turns(started_at) WHERE NOT confirmed;
CREATE UNIQUE INDEX reaction_owner_carry ON assistant_message_reaction_turns(machine_id,session_id,owner_input) WHERE owner_input<>'';
