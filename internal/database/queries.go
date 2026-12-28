package database

// Only use this for tables with one unique key. The keys and column names
// below are constants, all data is passed as parameters.
func (q Queries) upsert(statement, keys, column string, args ...any) error {
	if q.kind == MySQL {
		statement += " ON DUPLICATE KEY UPDATE " + column + "=VALUES(" + column + ")"
	} else {
		statement += " ON CONFLICT(" + keys + ") DO UPDATE SET " + column + "=excluded." + column
	}
	_, err := q.Exec(statement, args...)
	return err
}

func (q Queries) PutSetting(key, value string) error {
	return q.upsert("INSERT INTO settings(name,value) VALUES(?,?)", "name", "value", key, value)
}

func (q Queries) SaveGitLink(user, provider, payload string) error {
	return q.upsert("INSERT INTO git_links(username,provider,payload) VALUES(?,?,?)", "username,provider", "payload", user, provider, payload)
}

func (q Queries) Heartbeat(node string, at int64) error {
	return q.upsert("INSERT INTO nodes(name,heartbeat) VALUES(?,?)", "name", "heartbeat", node, at)
}

// MySQL's ON DUPLICATE KEY cannot target just the primary key. A duplicate
// workspace name or directory external ID must never overwrite another row.
// In a serialized write, update by ID first and insert only on a miss.
// clientFoundRows makes unchanged records count as matches too.
func (q Queries) updateMatched(statement string, args ...any) (bool, error) {
	result, err := q.Exec(statement, args...)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n != 0, err
}

func (q Queries) SaveWorkspace(id, org, owner, name, status, data string) error {
	statement := "INSERT INTO workspaces(id,org,owner,name,status,data) VALUES(?,?,?,?,?,?)"
	if q.kind == MySQL {
		matched, err := q.updateMatched("UPDATE workspaces SET owner=?,name=?,status=?,data=? WHERE id=?", owner, name, status, data, id)
		if err != nil || matched {
			return err
		}
	} else {
		statement += " ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,name=excluded.name,status=excluded.status,data=excluded.data"
	}
	_, err := q.Exec(statement, id, org, owner, name, status, data)
	return err
}

func (q Queries) SaveDirectory(kind, id, label, normalized, externalID, display string) error {
	var external any
	if externalID != "" {
		external = externalID
	}
	statement := "INSERT INTO directory(kind,id,label,normalized,external_id,display_name) VALUES(?,?,?,?,?,?)"
	if q.kind == MySQL {
		matched, err := q.updateMatched("UPDATE directory SET label=?,normalized=?,external_id=?,display_name=? WHERE kind=? AND id=?",
			label, normalized, external, display, kind, id)
		if err != nil || matched {
			return err
		}
	} else {
		statement += " ON CONFLICT(kind,id) DO UPDATE SET label=excluded.label,normalized=excluded.normalized,external_id=excluded.external_id,display_name=excluded.display_name"
	}
	_, err := q.Exec(statement, kind, id, label, normalized, external, display)
	return err
}

func (q Queries) InsertNotification(org, user string, at int64, kind, workspace, name string, build int) error {
	statement := "INSERT INTO notifications(org,username,at_time,kind,workspace,name,build) VALUES(?,?,?,?,?,?,?)"
	if q.kind == MySQL {
		statement += " ON DUPLICATE KEY UPDATE id=id"
	} else {
		statement += " ON CONFLICT(workspace,build,kind) DO NOTHING"
	}
	_, err := q.Exec(statement, org, user, at, kind, workspace, name, build)
	return err
}

// USAGE is reserved in MySQL. Keep the existing table name on all backends.
func (q Queries) usageTable() string {
	if q.kind == MySQL {
		return "`usage`"
	}
	return "usage"
}

func (q Queries) RecordStart(org, name string) error {
	statement := "INSERT INTO " + q.usageTable() + "(org,name,starts,seconds) VALUES(?,?,1,0)"
	if q.kind == MySQL {
		statement += " ON DUPLICATE KEY UPDATE starts=starts+1"
	} else {
		statement += " ON CONFLICT(org,name) DO UPDATE SET starts=usage.starts+1"
	}
	_, err := q.Exec(statement, org, name)
	return err
}

func (q Queries) AddSeconds(org, name string, seconds int64) error {
	_, err := q.Exec("UPDATE "+q.usageTable()+" SET seconds=seconds+? WHERE org=? AND name=?", seconds, org, name)
	return err
}

// EachUsage streams one organization's totals, or all organizations for /metrics.
func (q Queries) EachUsage(org string, visit func(org, name string, starts, seconds int64)) error {
	statement := "SELECT org,name,starts,seconds FROM " + q.usageTable()
	var args []any
	if org != "" {
		statement += " WHERE org=?"
		args = append(args, org)
	}
	rows, err := q.Query(statement, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var tenant, name string
		var starts, seconds int64
		if err := rows.Scan(&tenant, &name, &starts, &seconds); err != nil {
			return err
		}
		visit(tenant, name, starts, seconds)
	}
	return rows.Err()
}
