package main

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	scimSchema  = "urn:ietf:params:scim:schemas:core:2.0:"
	scimMessage = "urn:ietf:params:scim:api:messages:2.0:"
)

var scimFilter = regexp.MustCompile(`(?i)^(userName|displayName|externalId|id)\s+eq\s+"([^"]+)"$`)
var scimRemove = regexp.MustCompile(`(?i)^members\[\s*value\s+eq\s*"([^"]+)"\s*\]$`)

type scimEmail struct {
	Value   string `json:"value"`
	Primary bool   `json:"primary"`
}
type scimRef struct {
	Value string `json:"value"`
}
type scimResource struct {
	ID         string      `json:"id"`
	ExternalID string      `json:"externalId"`
	Name       string      `json:"userName"`
	Display    string      `json:"displayName"`
	Active     *bool       `json:"active"`
	Emails     []scimEmail `json:"emails"`
	Members    []scimRef   `json:"members"`
}

func (s scimResource) view(kind string) map[string]any {
	out := map[string]any{"schemas": []string{scimSchema + strings.TrimSuffix(kind, "s")}, "id": s.ID}
	if s.Display != "" {
		out["displayName"] = s.Display
	}
	if s.ExternalID != "" {
		out["externalId"] = s.ExternalID
	}
	if kind == "Users" {
		out["userName"], out["active"], out["emails"] = s.Name, s.Active, s.Emails
	} else {
		if s.Members == nil {
			s.Members = []scimRef{}
		}
		out["members"] = s.Members
	}
	return out
}

func scimJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
func (a *App) scimRoutes() {
	a.mux.HandleFunc("/scim/v2/{kind}", a.scim)
	a.mux.HandleFunc("/scim/v2/{kind}/{id}", a.scim)
}
func (a *App) scim(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if x := recover(); x != nil {
			e, ok := x.(apiError)
			if !ok {
				panic(x)
			}
			scimJSON(w, e.Code, map[string]any{"schemas": []string{scimMessage + "Error"}, "status": strconv.Itoa(e.Code), "detail": e.Message})
		}
	}()
	require(match(a.cfg.SCIM, bearer(r)), 401, "SCIM token required")
	kind, id := r.PathValue("kind"), r.PathValue("id")
	if kind == "ServiceProviderConfig" && id == "" && r.Method == "GET" {
		off := map[string]bool{"supported": false}
		scimJSON(w, 200, map[string]any{"schemas": []string{scimSchema + "ServiceProviderConfig"}, "patch": map[string]bool{"supported": true},
			"filter": map[string]any{"supported": true, "maxResults": 1000}, "bulk": map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
			"sort": off, "etag": off, "changePassword": off, "authenticationSchemes": []any{map[string]any{"type": "oauthbearertoken", "name": "Bearer", "description": "SCIM bearer token"}}})
		return
	}
	found(kind == "Users" || kind == "Groups")
	if r.Method == "GET" {
		a.scimRead(w, r, kind, id)
		return
	}
	require(id == "" && r.Method == "POST" || id != "" && (r.Method == "PUT" || r.Method == "PATCH" || r.Method == "DELETE"), 405, "method not supported")
	var raw []byte
	if r.Method != "DELETE" {
		media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
		require(media == "application/json" || media == "application/scim+json", 415, "SCIM JSON required")
		var err error
		raw, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
		require(err == nil, 413, "request too large")
		valid(len(raw) > 0 && strings.HasPrefix(strings.TrimSpace(string(raw)), "{") && json.Valid(raw), "expected a JSON object")
	}
	var item scimResource
	actor := system(defaultOrg)
	actor.Name, actor.IP = "@scim", remote(r)
	a.write(func(q query) {
		if id != "" {
			items := q.directory(kind, " AND d.id=?", []any{id}, 1, 0)
			found(len(items) == 1)
			item = items[0]
		}
		switch r.Method {
		case "POST", "PUT":
			var replacement scimResource
			valid(json.Unmarshal(raw, &replacement) == nil, "invalid resource")
			// The service assigns a stable resource ID, even when userName or
			// displayName changes at the identity provider.
			replacement.ID = id
			item = replacement
		case "PATCH":
			item.patch(kind, raw)
		}
		if kind == "Users" {
			q.scimUser(actor, &item, r.Method)
			if r.Method == "POST" && (a.oidc == nil || len(a.oidc.rules) == 0) {
				o, _ := q.org(defaultOrg)
				o.Members[item.ID] = Member{Role: "developer"}
				q.saveOrg(o)
			}
		} else {
			q.scimGroup(actor, &item, r.Method)
		}
	})
	if r.Method == "DELETE" {
		w.WriteHeader(204)
		return
	}
	status := 200
	if r.Method == "POST" {
		status = 201
		w.Header().Set("Location", a.cfg.URL.String()+"/scim/v2/"+kind+"/"+item.ID)
	}
	scimJSON(w, status, item.view(kind))
}

// The directory index separates immutable user and group IDs from mutable IdP
// names. A lookup by name or externalId does not scan all account JSON.
func (q query) saveDirectory(kind string, s scimResource) {
	label := s.Name
	if kind == "Groups" {
		label = s.Display
	}
	valid(strings.TrimSpace(label) != "" && len(label) <= 254 && len(s.ExternalID) <= 512 && len(s.Display) <= 254, "invalid name or externalId")
	key := strings.ToLower(label)
	var other string
	require(!q.one("SELECT id FROM directory WHERE kind=? AND id<>? AND (normalized=? OR external_id=NULLIF(?,''))", kind, s.ID, key, s.ExternalID).into(&other), 409, "name or externalId already exists")
	q.exec(`INSERT INTO directory(kind,id,label,normalized,external_id,display_name) VALUES(?,?,?,?,NULLIF(?,''),?)
		ON CONFLICT(kind,id) DO UPDATE SET label=excluded.label,normalized=excluded.normalized,external_id=excluded.external_id,display_name=excluded.display_name`,
		kind, s.ID, label, key, s.ExternalID, s.Display)
}

func (q query) directory(kind, where string, args []any, count, offset int) []scimResource {
	items := []scimResource{}
	index := map[string]int{}
	params := append([]any{kind}, args...)
	q.each(`SELECT d.id,d.label,coalesce(d.external_id,''),d.display_name,coalesce(u.data,'')
		FROM directory d LEFT JOIN users u ON d.kind='Users' AND u.name=d.id
		WHERE d.kind=?`+where+" ORDER BY d.id LIMIT ? OFFSET ?", append(params, count, offset), func(row *sql.Rows) {
		var s scimResource
		var raw string
		check(row.Scan(&s.ID, &s.Name, &s.ExternalID, &s.Display, &raw))
		if kind == "Users" {
			u := parse[User](raw)
			active := !u.Disabled
			s.Active = &active
			s.Emails = []scimEmail{{Value: u.Email, Primary: true}}
		} else {
			index[s.ID] = len(items)
		}
		items = append(items, s)
	})
	if len(index) > 0 {
		o, _ := q.org(defaultOrg)
		for user, m := range o.Members {
			for _, g := range m.Groups {
				if pos, ok := index[g]; ok {
					items[pos].Members = append(items[pos].Members, scimRef{Value: user})
				}
			}
		}
		for n := range items {
			items[n].sortMembers()
		}
	}
	return items
}
func (a *App) scimRead(w http.ResponseWriter, r *http.Request, kind, id string) {
	if id != "" {
		items := a.directory(kind, " AND d.id=?", []any{id}, 1, 0)
		found(len(items) == 1)
		scimJSON(w, 200, items[0].view(kind))
		return
	}
	params := r.URL.Query()
	var where string
	var args []any
	if raw := params.Get("filter"); raw != "" {
		m := scimFilter.FindStringSubmatch(strings.TrimSpace(raw))
		valid(len(m) == 3, "expected a supported equality filter")
		v := m[2]
		switch strings.ToLower(m[1]) {
		case "id":
			where = " AND d.id=?"
		case "externalid":
			where = " AND d.external_id=?"
		default:
			valid(strings.EqualFold(m[1], "userName") == (kind == "Users"), "unsupported filter attribute")
			where = " AND d.normalized=?"
			v = strings.ToLower(v)
		}
		args = []any{v}
	}
	start, _ := strconv.Atoi(params.Get("startIndex"))
	start = max(start, 1)
	count, err := strconv.Atoi(params.Get("count"))
	if err != nil {
		count = 100
	}
	count = min(max(count, 0), 1000)
	var total int
	a.one("SELECT count(*) FROM directory d WHERE d.kind=?"+where, append([]any{kind}, args...)...).into(&total)
	list := []any{}
	for _, s := range a.directory(kind, where, args, count, start-1) {
		list = append(list, s.view(kind))
	}
	scimJSON(w, 200, map[string]any{"schemas": []string{scimMessage + "ListResponse"}, "totalResults": total, "itemsPerPage": len(list), "startIndex": start, "Resources": list})
}

func (q query) scimUser(actor Identity, s *scimResource, method string) {
	s.Name = strings.ToLower(strings.TrimSpace(s.Name))
	email := ""
	for _, e := range s.Emails {
		if e.Primary || email == "" {
			email = strings.ToLower(e.Value)
		}
	}
	if email == "" && validEmail(s.Name) {
		email = s.Name
	}
	valid(validEmail(email), "a primary email is required")
	if method == "POST" {
		s.ID = s.Name
		if !slug.MatchString(s.ID) {
			s.ID = "u-" + random(8)
		}
	}
	u, exists := q.user(s.ID)
	var other string
	require(!q.one("SELECT name FROM users WHERE email=? AND name<>?", email, s.ID).into(&other), 409, "email already in use")
	if method == "POST" {
		require(!exists, 409, "account already exists")
		u = User{Name: s.ID, Email: email, Source: "scim", Created: now()}
		q.exec("INSERT INTO users(name,email,password,data) VALUES(?,?,'',?)", u.Name, email, encode(u))
	} else {
		found(exists && u.Source == "scim")
	}
	oldEmail := u.Email
	u.Email = email
	if s.Active != nil {
		u.Disabled = !*s.Active
	}
	if method == "DELETE" {
		u.Disabled = true
	}
	active := !u.Disabled
	s.Active = &active
	s.Emails = []scimEmail{{Value: email, Primary: true}}
	q.saveUser(u)
	q.saveDirectory("Users", *s)
	if u.Disabled || email != oldEmail {
		q.revoke(s.ID)
	}
	if u.Disabled {
		q.shutdownUser(s.ID, "")
	}
	q.event(actor, "scim.user."+strings.ToLower(method), s.ID, "active="+strconv.FormatBool(active))
}
func (s *scimResource) sortMembers() {
	slices.SortFunc(s.Members, func(a, b scimRef) int { return strings.Compare(a.Value, b.Value) })
	s.Members = slices.Compact(s.Members)
}
