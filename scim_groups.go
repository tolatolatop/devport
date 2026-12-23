package main

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// SCIM controls the membership of groups that it creates. An organization
// administrator controls any local role, template access or quota they confer.
func (q query) scimGroup(actor Identity, s *scimResource, method string) {
	o, _ := q.org(defaultOrg)
	if method == "POST" {
		s.ID = "scim-" + random(8)
		_, exists := o.Groups[s.ID]
		require(!exists, 409, "group identifier in use")
	} else {
		found(o.Groups[s.ID].Directory != "")
	}
	if method == "DELETE" {
		for _, t := range o.Templates {
			require(!slices.Contains(t.Groups, s.ID), 409, "group is used by a template")
		}
		s.Members = nil
		delete(o.Groups, s.ID)
		q.exec("DELETE FROM directory WHERE kind='Groups' AND id=?", s.ID)
	} else {
		s.Display = strings.TrimSpace(s.Display)
		q.saveDirectory("Groups", *s)
		g := o.Groups[s.ID]
		g.Directory = s.Display
		o.Groups[s.ID] = g
	}
	s.sortMembers()
	selected := make(map[string]bool, len(s.Members))
	for _, ref := range s.Members {
		_, joined := o.Members[ref.Value]
		valid(joined, "all members must already belong to the default organization")
		selected[ref.Value] = true
	}
	// Validate in batches to avoid a database round trip per member, while
	// keeping bind parameter counts below both engines' limits.
	for batch := range slices.Chunk(s.Members, 500) {
		args := make([]any, len(batch))
		for n, m := range batch {
			args[n] = m.Value
		}
		var n int
		q.one("SELECT count(*) FROM directory WHERE kind='Users' AND id IN (?"+strings.Repeat(",?", len(args)-1)+")", args...).into(&n)
		valid(n == len(args), "only SCIM users can join a directory group")
	}
	for name, m := range o.Members {
		member := slices.Contains(m.Groups, s.ID)
		if member == selected[name] {
			continue
		}
		if member {
			m.Groups = slices.DeleteFunc(m.Groups, func(g string) bool { return g == s.ID })
		} else {
			m.Groups = append(m.Groups, s.ID)
		}
		o.Members[name] = m
	}
	q.saveOrg(o)
	q.event(actor, "scim.group."+strings.ToLower(method), s.ID, "members="+strconv.Itoa(len(s.Members)))
}

func (s *scimResource) patch(kind string, data []byte) {
	var request struct {
		Operations []struct {
			Op, Path string
			Value    json.RawMessage
		}
	}
	valid(json.Unmarshal(data, &request) == nil && len(request.Operations) > 0 && len(request.Operations) <= 1000, "expected 1 to 1000 operations")
	for _, change := range request.Operations {
		op := strings.ToLower(change.Op)
		valid(op == "add" || op == "replace" || op == "remove", "unsupported operation")
		if change.Path == "" {
			var attrs map[string]json.RawMessage
			valid(op != "remove" && json.Unmarshal(change.Value, &attrs) == nil && len(attrs) > 0, "expected a non-empty attribute object")
			for path, v := range attrs {
				s.apply(kind, op, path, v)
			}
		} else {
			s.apply(kind, op, change.Path, change.Value)
		}
	}
}

func (s *scimResource) apply(kind, op, path string, value json.RawMessage) {
	if m := scimRemove.FindStringSubmatch(path); kind == "Groups" && len(m) == 2 && op == "remove" {
		s.Members = slices.DeleteFunc(s.Members, func(x scimRef) bool { return x.Value == m[1] })
		return
	}
	key := strings.ToLower(path)
	if op == "remove" {
		switch key {
		case "externalid":
			s.ExternalID = ""
		case "displayname":
			valid(kind == "Users", "displayName is required")
			s.Display = ""
		case "members":
			valid(kind == "Groups", "group attribute")
			s.Members = nil
		default:
			fail(400, "unsupported removal path")
		}
		return
	}
	valid(len(value) > 0 && string(value) != "null", "missing value")
	var target any
	switch key {
	case "externalid":
		target = &s.ExternalID
	case "displayname":
		target = &s.Display
	case "username":
		valid(kind == "Users", "user attribute")
		target = &s.Name
	case "active":
		valid(kind == "Users", "user attribute")
		target = &s.Active
	case "emails":
		valid(kind == "Users", "user attribute")
		target = &s.Emails
	case "members":
		var refs []scimRef
		valid(kind == "Groups" && json.Unmarshal(value, &refs) == nil, "expected an array of members")
		if op == "replace" {
			s.Members = nil
		}
		s.Members = append(s.Members, refs...)
		return
	default:
		fail(400, "unsupported patch path")
	}
	valid(json.Unmarshal(value, target) == nil, "invalid attribute value")
}

// Directory membership is stored alongside local memberships. Keep it intact
// when an administrator edits a user's local role or OIDC re-syncs its claims.
func (o Organization) directoryGroups(m Member) []string {
	var names []string
	for _, g := range m.Groups {
		if o.Groups[g].Directory != "" {
			names = append(names, g)
		}
	}
	slices.Sort(names)
	return names
}
