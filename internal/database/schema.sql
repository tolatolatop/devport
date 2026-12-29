CREATE TABLE IF NOT EXISTS settings (
    name TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
    name TEXT PRIMARY KEY,
    email TEXT UNIQUE NOT NULL,
    password TEXT NOT NULL,
    data TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS directory (
    kind TEXT NOT NULL,
    id TEXT NOT NULL,
    label TEXT NOT NULL,
    normalized TEXT NOT NULL,
    external_id TEXT,
    display_name TEXT NOT NULL,
    PRIMARY KEY(kind,id),
    UNIQUE(kind,normalized),
    UNIQUE(kind,external_id)
);

CREATE TABLE IF NOT EXISTS git_links (
    username TEXT NOT NULL REFERENCES users(name),
    provider TEXT NOT NULL,
    payload TEXT NOT NULL,
    PRIMARY KEY(username,provider)
);

CREATE TABLE IF NOT EXISTS subjects (
    subject TEXT PRIMARY KEY,
    username TEXT NOT NULL UNIQUE REFERENCES users(name)
);

CREATE TABLE IF NOT EXISTS sessions (
    token TEXT PRIMARY KEY,
    username TEXT NOT NULL REFERENCES users(name),
    expires BIGINT NOT NULL,
    created BIGINT NOT NULL,
    label TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_user ON sessions(username);
CREATE INDEX IF NOT EXISTS sessions_expiry ON sessions(expires);

CREATE TABLE IF NOT EXISTS grants (
    token TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions(token) ON DELETE CASCADE,
    workspace TEXT NOT NULL,
    port INTEGER NOT NULL,
    expires BIGINT NOT NULL,
    kind TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS grants_session ON grants(session_id);
CREATE INDEX IF NOT EXISTS grants_expiry ON grants(expires);

CREATE TABLE IF NOT EXISTS orgs (
    name TEXT PRIMARY KEY,
    data TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS invitations (
    token TEXT PRIMARY KEY,
    org TEXT NOT NULL REFERENCES orgs(name),
    email TEXT NOT NULL,
    issuer TEXT NOT NULL REFERENCES users(name),
    expires BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS invitations_expiry ON invitations(expires);

CREATE TABLE IF NOT EXISTS versions (
    org TEXT NOT NULL,
    name TEXT NOT NULL,
    version INTEGER NOT NULL,
    data TEXT NOT NULL,
    PRIMARY KEY(org,name,version)
);

CREATE TABLE IF NOT EXISTS workspaces (
    id TEXT PRIMARY KEY,
    org TEXT NOT NULL REFERENCES orgs(name),
    owner TEXT NOT NULL,
    name TEXT NOT NULL,
    status TEXT NOT NULL,
    lease BIGINT NOT NULL DEFAULT 0,
    data TEXT NOT NULL,
    UNIQUE(org,owner,name)
);
CREATE INDEX IF NOT EXISTS workspaces_state ON workspaces(status,lease);
CREATE INDEX IF NOT EXISTS workspaces_owner ON workspaces(owner,org);

CREATE TABLE IF NOT EXISTS workspace_shares (
    username TEXT NOT NULL,
    workspace TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    PRIMARY KEY(username,workspace)
);
CREATE INDEX IF NOT EXISTS shares_workspace ON workspace_shares(workspace);

CREATE TABLE IF NOT EXISTS events (
    id {{auto_id}} PRIMARY KEY,
    at_time BIGINT NOT NULL,
    org TEXT NOT NULL,
    actor TEXT NOT NULL,
    action TEXT NOT NULL,
    target TEXT NOT NULL,
    detail TEXT NOT NULL,
    ip TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS events_org ON events(org,id);
CREATE INDEX IF NOT EXISTS events_target ON events(org,target,id);
CREATE INDEX IF NOT EXISTS events_action ON events(org,action,id);

CREATE TABLE IF NOT EXISTS notifications (
    id {{auto_id}} PRIMARY KEY,
    org TEXT NOT NULL,
    username TEXT NOT NULL,
    at_time BIGINT NOT NULL,
    kind TEXT NOT NULL,
    workspace TEXT NOT NULL,
    name TEXT NOT NULL,
    build INTEGER NOT NULL,
    seen INTEGER NOT NULL DEFAULT 0,
    UNIQUE(workspace,build,kind)
);
CREATE INDEX IF NOT EXISTS notifications_inbox ON notifications(org,username,id);
CREATE INDEX IF NOT EXISTS notifications_unread ON notifications(org,username) WHERE seen=0;
CREATE INDEX IF NOT EXISTS notifications_expiry ON notifications(at_time);

CREATE TABLE IF NOT EXISTS usage (
    org TEXT NOT NULL,
    name TEXT NOT NULL,
    starts BIGINT NOT NULL,
    seconds BIGINT NOT NULL,
    PRIMARY KEY(org,name)
);

CREATE TABLE IF NOT EXISTS nodes (
    name TEXT PRIMARY KEY,
    heartbeat BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS oidc_states (
    id TEXT PRIMARY KEY,
    expires BIGINT NOT NULL,
    data TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS slaves (
    name TEXT PRIMARY KEY,
    token_hash TEXT NOT NULL,
    pending_hash TEXT NOT NULL,
    data TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS slave_assignments (
    workspace TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    slave_name TEXT NOT NULL REFERENCES slaves(name),
    cpu INTEGER NOT NULL,
    memory_mb INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS assignments_slave ON slave_assignments(slave_name);
