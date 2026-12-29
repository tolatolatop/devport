CREATE TABLE IF NOT EXISTS settings (
    name VARBINARY(64) PRIMARY KEY,
    value LONGTEXT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

INSERT INTO settings(name,value) VALUES('write_lock','1') ON DUPLICATE KEY UPDATE name=name;

CREATE TABLE IF NOT EXISTS users (
    name VARBINARY(64) PRIMARY KEY,
    email VARBINARY(254) NOT NULL UNIQUE,
    password VARBINARY(255) NOT NULL,
    data LONGTEXT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS directory (
    kind VARBINARY(16) NOT NULL,
    id VARBINARY(64) NOT NULL,
    label TEXT NOT NULL,
    normalized VARBINARY(512) NOT NULL,
    external_id VARBINARY(512),
    display_name TEXT NOT NULL,
    PRIMARY KEY(kind,id),
    UNIQUE(kind,normalized),
    UNIQUE(kind,external_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS git_links (
    username VARBINARY(64) NOT NULL,
    provider VARBINARY(64) NOT NULL,
    payload LONGTEXT NOT NULL,
    PRIMARY KEY(username,provider),
    FOREIGN KEY(username) REFERENCES users(name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- A full issuer + subject can exceed InnoDB's 767-byte key limit.
-- The hash enforces uniqueness. Lookups still compare the complete value.
CREATE TABLE IF NOT EXISTS subjects (
    subject BLOB NOT NULL,
    username VARBINARY(64) PRIMARY KEY,
    subject_hash BINARY(32) GENERATED ALWAYS AS (UNHEX(SHA2(subject,256))) STORED,
    UNIQUE(subject_hash),
    INDEX subjects_lookup(subject(256)),
    FOREIGN KEY(username) REFERENCES users(name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS sessions (
    token VARBINARY(64) PRIMARY KEY,
    username VARBINARY(64) NOT NULL,
    expires BIGINT NOT NULL,
    created BIGINT NOT NULL,
    label TEXT NOT NULL,
    INDEX sessions_user(username),
    INDEX sessions_expiry(expires),
    FOREIGN KEY(username) REFERENCES users(name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS grants (
    token VARBINARY(64) PRIMARY KEY,
    session_id VARBINARY(64) NOT NULL,
    workspace VARBINARY(64) NOT NULL,
    port INTEGER NOT NULL,
    expires BIGINT NOT NULL,
    kind VARBINARY(32) NOT NULL,
    INDEX grants_session(session_id),
    INDEX grants_expiry(expires),
    FOREIGN KEY(session_id) REFERENCES sessions(token) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS orgs (
    name VARBINARY(64) PRIMARY KEY,
    data LONGTEXT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS invitations (
    token VARBINARY(64) PRIMARY KEY,
    org VARBINARY(64) NOT NULL,
    email VARBINARY(254) NOT NULL,
    issuer VARBINARY(64) NOT NULL,
    expires BIGINT NOT NULL,
    INDEX invitations_expiry(expires),
    FOREIGN KEY(org) REFERENCES orgs(name),
    FOREIGN KEY(issuer) REFERENCES users(name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS versions (
    org VARBINARY(64) NOT NULL,
    name VARBINARY(64) NOT NULL,
    version INTEGER NOT NULL,
    data LONGTEXT NOT NULL,
    PRIMARY KEY(org,name,version)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS workspaces (
    id VARBINARY(64) PRIMARY KEY,
    org VARBINARY(64) NOT NULL,
    owner VARBINARY(64) NOT NULL,
    name VARBINARY(64) NOT NULL,
    status VARBINARY(32) NOT NULL,
    lease BIGINT NOT NULL DEFAULT 0,
    data LONGTEXT NOT NULL,
    UNIQUE(org,owner,name),
    INDEX workspaces_state(status,lease),
    INDEX workspaces_owner(owner,org),
    FOREIGN KEY(org) REFERENCES orgs(name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS workspace_shares (
    username VARBINARY(64) NOT NULL,
    workspace VARBINARY(64) NOT NULL,
    PRIMARY KEY(username,workspace),
    INDEX shares_workspace(workspace),
    FOREIGN KEY(workspace) REFERENCES workspaces(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS events (
    id BIGINT AUTO_INCREMENT PRIMARY KEY,
    at_time BIGINT NOT NULL,
    org VARBINARY(64) NOT NULL,
    actor VARBINARY(64) NOT NULL,
    action VARBINARY(64) NOT NULL,
    target VARBINARY(512) NOT NULL,
    detail LONGTEXT NOT NULL,
    ip TEXT NOT NULL,
    INDEX events_org(org,id),
    INDEX events_target(org,target,id),
    INDEX events_action(org,action,id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS notifications (
    id BIGINT AUTO_INCREMENT PRIMARY KEY,
    org VARBINARY(64) NOT NULL,
    username VARBINARY(64) NOT NULL,
    at_time BIGINT NOT NULL,
    kind VARBINARY(32) NOT NULL,
    workspace VARBINARY(64) NOT NULL,
    name VARBINARY(64) NOT NULL,
    build INTEGER NOT NULL,
    seen INTEGER NOT NULL DEFAULT 0,
    UNIQUE(workspace,build,kind),
    INDEX notifications_inbox(org,username,id),
    INDEX notifications_unread(org,username,seen),
    INDEX notifications_expiry(at_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS `usage` (
    org VARBINARY(64) NOT NULL,
    name VARBINARY(64) NOT NULL,
    starts BIGINT NOT NULL,
    seconds BIGINT NOT NULL,
    PRIMARY KEY(org,name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS nodes (
    name VARBINARY(512) PRIMARY KEY,
    heartbeat BIGINT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS oidc_states (
    id VARBINARY(64) PRIMARY KEY,
    expires BIGINT NOT NULL,
    data LONGTEXT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS slaves (
    name VARBINARY(64) PRIMARY KEY,
    token_hash VARBINARY(64) NOT NULL,
    pending_hash VARBINARY(64) NOT NULL,
    data LONGTEXT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS slave_assignments (
    workspace VARBINARY(64) PRIMARY KEY,
    slave_name VARBINARY(64) NOT NULL,
    cpu INTEGER NOT NULL,
    memory_mb INTEGER NOT NULL,
    INDEX assignments_slave(slave_name),
    FOREIGN KEY(workspace) REFERENCES workspaces(id) ON DELETE CASCADE,
    FOREIGN KEY(slave_name) REFERENCES slaves(name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
