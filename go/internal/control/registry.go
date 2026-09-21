package control

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"orchestrator/internal/discovery"
)

const registryFreshness = 15 * time.Minute

var registryName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

type Registration struct {
	ID                string              `json:"registration_id"`
	Kind              string              `json:"kind"`
	Name              string              `json:"name"`
	Endpoint          string              `json:"endpoint"`
	CredentialRef     string              `json:"credential_ref,omitempty"`
	Tags              []string            `json:"tags"`
	RequestedProtocol string              `json:"requested_protocol_version,omitempty"`
	Enabled           bool                `json:"enabled"`
	Status            string              `json:"status"`
	SnapshotDigest    string              `json:"snapshot_digest"`
	Generation        int64               `json:"generation"`
	LastError         string              `json:"last_error,omitempty"`
	DiscoveredAt      *time.Time          `json:"discovered_at,omitempty"`
	CreatedAt         time.Time           `json:"created_at"`
	UpdatedAt         time.Time           `json:"updated_at"`
	Snapshot          *discovery.Snapshot `json:"snapshot,omitempty"`
}

func registryKind(r *http.Request) (string, error) {
	switch r.PathValue("kind") {
	case "mcp-servers":
		return "mcp", nil
	case "a2a-agents":
		return "a2a", nil
	}
	return "", problem(404, "unknown registry kind")
}

const registrationColumns = `r.id,r.kind,r.name,r.endpoint,r.credential_ref,r.tags,r.requested_protocol_version,r.enabled,r.status,r.snapshot_digest,r.generation,r.last_error,r.discovered_at,r.created_at,r.updated_at`

type scanner interface{ Scan(...any) error }

func scanRegistration(row scanner, withSnapshot bool) (Registration, error) {
	var reg Registration
	var tags, snapshot []byte
	args := []any{&reg.ID, &reg.Kind, &reg.Name, &reg.Endpoint, &reg.CredentialRef, &tags, &reg.RequestedProtocol, &reg.Enabled, &reg.Status, &reg.SnapshotDigest, &reg.Generation, &reg.LastError, &reg.DiscoveredAt, &reg.CreatedAt, &reg.UpdatedAt}
	if withSnapshot {
		args = append(args, &snapshot)
	}
	if err := row.Scan(args...); err != nil {
		return reg, err
	}
	if err := json.Unmarshal(tags, &reg.Tags); err != nil {
		return reg, err
	}
	if len(snapshot) > 0 {
		if err := json.Unmarshal(snapshot, &reg.Snapshot); err != nil {
			return reg, err
		}
	}
	return reg, nil
}
func (s *Server) readRegistration(ctx context.Context, id string) (Registration, error) {
	return scanRegistration(s.DB.QueryRow(ctx, `SELECT `+registrationColumns+`,s.metadata FROM registrations r LEFT JOIN registration_snapshots s ON s.registration_id=r.id AND s.digest=r.snapshot_digest WHERE r.id=$1 AND r.tenant_id=$2`, id, s.Config.TenantID), true)
}
func (s *Server) registrationForPath(r *http.Request) (Registration, error) {
	kind, err := registryKind(r)
	if err != nil {
		return Registration{}, err
	}
	reg, err := s.readRegistration(r.Context(), r.PathValue("registration"))
	if err != nil {
		return reg, err
	}
	if reg.Kind != kind {
		return reg, pgx.ErrNoRows
	}
	return reg, nil
}
func registryEvent(ctx context.Context, tx pgx.Tx, tenant, id, kind string, details any) error {
	raw, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO registration_events(id,registration_id,tenant_id,type,details) VALUES($1,$2,$3,$4,$5)`, uuid.NewString(), id, tenant, kind, raw)
	return err
}

type registrationInput struct {
	Name            string   `json:"name"`
	Endpoint        string   `json:"endpoint"`
	CredentialRef   string   `json:"credential_ref,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	ProtocolVersion string   `json:"protocol_version,omitempty"`
}

func validateRegistrationInput(kind string, in *registrationInput) error {
	if !registryName.MatchString(in.Name) {
		return problem(422, "name must use 1..63 lowercase letters, digits, underscores or hyphens")
	}
	if len(in.Tags) > 16 {
		return problem(422, "at most 16 tags are allowed")
	}
	for _, tag := range in.Tags {
		if !registryName.MatchString(tag) {
			return problem(422, "tags must use the same format as names")
		}
	}
	sort.Strings(in.Tags)
	unique := []string{}
	for _, tag := range in.Tags {
		if len(unique) == 0 || unique[len(unique)-1] != tag {
			unique = append(unique, tag)
		}
	}
	in.Tags = unique
	if in.CredentialRef != "" && (!strings.HasPrefix(in.CredentialRef, "orchestrator/registry/") || len(in.CredentialRef) > 200 || strings.ContainsAny(in.CredentialRef, "\r\n\x00")) {
		return problem(422, "credential_ref must reference an orchestrator/registry/ Secrets Manager record")
	}
	if kind == "mcp" {
		if in.ProtocolVersion == "" {
			in.ProtocolVersion = "2025-11-25"
		}
		if in.ProtocolVersion != "2025-11-25" && in.ProtocolVersion != "2026-07-28" {
			return problem(422, "unsupported MCP discovery protocol version")
		}
	} else if in.ProtocolVersion != "" && in.ProtocolVersion != "1.0" && in.ProtocolVersion != "0.3" && in.ProtocolVersion != "0.3.0" {
		return problem(422, "A2A discovery accepts protocol versions 1.0 and 0.3.0")
	}
	return nil
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) error {
	kind, err := registryKind(r)
	if err != nil {
		return err
	}
	var in registrationInput
	if err = decode(r, &in); err != nil {
		return err
	}
	if err = validateRegistrationInput(kind, &in); err != nil {
		return err
	}
	endpoint, err := s.Discovery.ValidateEndpoint(in.Endpoint)
	if err != nil {
		return problem(422, "endpoint is invalid or its origin is not operator-approved")
	}
	in.Endpoint = endpoint
	raw, _ := json.Marshal(in)
	configHash := digest(raw)
	tags, _ := json.Marshal(in.Tags)
	ctx := r.Context()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Serialize only admission in this tenant. Discovery never holds a DB lock.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "registry/"+s.Config.TenantID); err != nil {
		return err
	}
	var existing, stored string
	err = tx.QueryRow(ctx, `SELECT id,config_hash FROM registrations WHERE tenant_id=$1 AND kind=$2 AND (name=$3 OR endpoint=$4) LIMIT 1`, s.Config.TenantID, kind, in.Name, in.Endpoint).Scan(&existing, &stored)
	if err == nil {
		if stored != configHash {
			return problem(409, "registration name or endpoint already has different configuration")
		}
		if err = tx.Commit(ctx); err != nil {
			return err
		}
		reg, e := s.readRegistration(ctx, existing)
		if e != nil {
			return e
		}
		write(w, 200, reg)
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT COUNT(*) FROM registrations WHERE tenant_id=$1`, s.Config.TenantID).Scan(&count); err != nil {
		return err
	}
	if count >= 128 {
		return problem(409, "local registry capacity of 128 registrations reached")
	}
	id := uuid.NewString()
	_, err = tx.Exec(ctx, `INSERT INTO registrations(id,tenant_id,kind,name,endpoint,credential_ref,tags,requested_protocol_version,config_hash) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, s.Config.TenantID, kind, in.Name, in.Endpoint, in.CredentialRef, tags, in.ProtocolVersion, configHash)
	if err != nil {
		return err
	}
	if err = registryEvent(ctx, tx, s.Config.TenantID, id, "registration.created", map[string]string{"kind": kind, "name": in.Name}); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	reg, err := s.readRegistration(ctx, id)
	if err != nil {
		return err
	}
	if err = s.performRefresh(ctx, reg); err != nil {
		return err
	}
	reg, err = s.readRegistration(ctx, id)
	if err != nil {
		return err
	}
	write(w, 201, reg)
	return nil
}

func (s *Server) getRegistration(w http.ResponseWriter, r *http.Request) error {
	reg, err := s.registrationForPath(r)
	if err != nil {
		return err
	}
	write(w, 200, reg)
	return nil
}
func (s *Server) listRegistrations(w http.ResponseWriter, r *http.Request) error {
	kind, err := registryKind(r)
	if err != nil {
		return err
	}
	rows, err := s.DB.Query(r.Context(), `SELECT `+registrationColumns+` FROM registrations r WHERE tenant_id=$1 AND kind=$2 ORDER BY name`, s.Config.TenantID, kind)
	if err != nil {
		return err
	}
	defer rows.Close()
	result := []Registration{}
	for rows.Next() {
		reg, e := scanRegistration(rows, false)
		if e != nil {
			return e
		}
		result = append(result, reg)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	write(w, 200, map[string]any{"schema_version": "1", "registrations": result})
	return nil
}
func (s *Server) toggleRegistration(w http.ResponseWriter, r *http.Request) error {
	reg, err := s.registrationForPath(r)
	if err != nil {
		return err
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err = decode(r, &in); err != nil {
		return err
	}
	if in.Enabled == nil {
		return problem(422, "enabled is required")
	}
	tx, err := s.DB.Begin(r.Context())
	if err != nil {
		return err
	}
	defer tx.Rollback(r.Context())
	result, err := tx.Exec(r.Context(), `UPDATE registrations SET enabled=$1,generation=generation+1,status=CASE WHEN $1 THEN 'PENDING' ELSE status END,next_refresh_at=NOW(),updated_at=NOW() WHERE id=$2 AND tenant_id=$3 AND enabled<>$1`, *in.Enabled, reg.ID, s.Config.TenantID)
	if err != nil {
		return err
	}
	if result.RowsAffected() > 0 {
		if err = registryEvent(r.Context(), tx, s.Config.TenantID, reg.ID, "registration.enabled_changed", map[string]bool{"enabled": *in.Enabled}); err != nil {
			return err
		}
	}
	if err = tx.Commit(r.Context()); err != nil {
		return err
	}
	reg, err = s.readRegistration(r.Context(), reg.ID)
	if err != nil {
		return err
	}
	if *in.Enabled && reg.Status == "PENDING" {
		if err = s.performRefresh(r.Context(), reg); err != nil {
			return err
		}
		reg, err = s.readRegistration(r.Context(), reg.ID)
		if err != nil {
			return err
		}
	}
	write(w, 200, reg)
	return nil
}
func (s *Server) refreshRegistration(w http.ResponseWriter, r *http.Request) error {
	var body struct{}
	if err := decode(r, &body); err != nil {
		return err
	}
	reg, err := s.registrationForPath(r)
	if err != nil {
		return err
	}
	if !reg.Enabled {
		return problem(409, "registration is disabled")
	}
	if err = s.performRefresh(r.Context(), reg); err != nil {
		return err
	}
	reg, err = s.readRegistration(r.Context(), reg.ID)
	if err != nil {
		return err
	}
	write(w, 200, reg)
	return nil
}

func (s *Server) registryCredential(ctx context.Context, ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	value, err := s.Cloud.Secrets.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(ref)})
	if err != nil || value == nil || value.SecretString == nil {
		return "", fmt.Errorf("credential unavailable")
	}
	var secret struct {
		BearerToken string `json:"bearer_token"`
	}
	if len(*value.SecretString) > 8192 || json.Unmarshal([]byte(*value.SecretString), &secret) != nil || len(secret.BearerToken) < 1 || len(secret.BearerToken) > 4096 || strings.ContainsAny(secret.BearerToken, "\r\n\x00") {
		return "", fmt.Errorf("credential unavailable")
	}
	return secret.BearerToken, nil
}
func (s *Server) performRefresh(parent context.Context, reg Registration) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	bearer, err := s.registryCredential(ctx, reg.CredentialRef)
	code := ""
	var snapshot *discovery.Snapshot
	if err != nil {
		code = "credential_unavailable"
	} else {
		snapshot, err = s.Discovery.Discover(ctx, reg.Kind, reg.Endpoint, bearer, reg.RequestedProtocol)
		if err != nil {
			code = "discovery_failed"
			var de *discovery.Error
			if errors.As(err, &de) {
				switch de.Code {
				case "invalid_endpoint", "forbidden_endpoint", "unsupported_protocol", "invalid_metadata", "upstream_failure":
					code = de.Code
				}
			}
		}
	}
	var metadata []byte
	sha := ""
	if code == "" {
		metadata, err = json.Marshal(snapshot)
		if err != nil || snapshot == nil || len(metadata) > 524288 || !postgresJSONSafe(metadata) {
			code = "invalid_metadata"
		} else {
			sha = digest(metadata)
		}
	}
	// Use the request context, not the expired outbound-I/O deadline, to record a
	// failed probe. Compare generations so late probes cannot undo disable/refresh.
	tx, err := s.DB.Begin(parent)
	if err != nil {
		return err
	}
	defer tx.Rollback(parent)
	var generation int64
	var enabled bool
	if err = tx.QueryRow(parent, `SELECT generation,enabled FROM registrations WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, reg.ID, s.Config.TenantID).Scan(&generation, &enabled); err != nil {
		return err
	}
	if generation != reg.Generation || !enabled {
		return nil
	}
	state := "READY"
	eventType := "registration.refreshed"
	if code != "" {
		state = "ERROR"
		eventType = "registration.refresh_failed"
		sha = reg.SnapshotDigest
	} else {
		if _, err = tx.Exec(parent, `INSERT INTO registration_snapshots(registration_id,digest,metadata) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, reg.ID, sha, metadata); err != nil {
			return err
		}
	}
	_, err = tx.Exec(parent, `UPDATE registrations SET status=$1,last_error=$2,snapshot_digest=$3,generation=generation+1,discovered_at=CASE WHEN $1='READY' THEN NOW() ELSE discovered_at END,next_refresh_at=NOW()+INTERVAL '5 minutes',updated_at=NOW() WHERE id=$4 AND tenant_id=$5`, state, code, sha, reg.ID, s.Config.TenantID)
	if err != nil {
		return err
	}
	if err = registryEvent(parent, tx, s.Config.TenantID, reg.ID, eventType, map[string]string{"snapshot_digest": sha, "error_code": code}); err != nil {
		return err
	}
	return tx.Commit(parent)
}

// JSONB rejects NUL even when escaped in valid JSON. Do not use case-folded
// request-field validation here: schema property names are case-sensitive.
func postgresJSONSafe(raw []byte) bool {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	var valid func(any) bool
	valid = func(v any) bool {
		switch x := v.(type) {
		case string:
			return !strings.ContainsRune(x, 0)
		case []any:
			for _, item := range x {
				if !valid(item) {
					return false
				}
			}
		case map[string]any:
			for key, item := range x {
				if strings.ContainsRune(key, 0) || !valid(item) {
					return false
				}
			}
		}
		return true
	}
	return valid(value)
}

func (s *Server) RefreshRegistry(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			var batch sync.WaitGroup
			for n := 0; n < 4; n++ {
				batch.Add(1)
				go func() {
					defer batch.Done()
					probe, cancel := context.WithTimeout(ctx, 12*time.Second)
					// Claim a lease using one statement; several API replicas can share polling.
					var id string
					err := s.DB.QueryRow(probe, `WITH due AS (SELECT id FROM registrations WHERE tenant_id=$1 AND enabled AND next_refresh_at<=NOW() ORDER BY next_refresh_at FOR UPDATE SKIP LOCKED LIMIT 1) UPDATE registrations SET next_refresh_at=NOW()+INTERVAL '30 seconds' FROM due WHERE registrations.id=due.id RETURNING registrations.id`, s.Config.TenantID).Scan(&id)
					if err == nil {
						if reg, e := s.readRegistration(probe, id); e == nil {
							_ = s.performRefresh(probe, reg)
						}
					}
					cancel()
				}()
			}
			batch.Wait()
		}
	}
}
func (s *Server) registrationEvents(w http.ResponseWriter, r *http.Request) error {
	reg, err := s.registrationForPath(r)
	if err != nil {
		return err
	}
	rows, err := s.DB.Query(r.Context(), `SELECT id,type,details,created_at FROM registration_events WHERE tenant_id=$1 AND registration_id=$2 ORDER BY created_at DESC,id LIMIT 100`, s.Config.TenantID, reg.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	events := []map[string]any{}
	for rows.Next() {
		var id, kind string
		var details json.RawMessage
		var created time.Time
		if err = rows.Scan(&id, &kind, &details, &created); err != nil {
			return err
		}
		events = append(events, map[string]any{"event_id": id, "type": kind, "details": details, "created_at": created})
	}
	if err = rows.Err(); err != nil {
		return err
	}
	write(w, 200, map[string]any{"events": events})
	return nil
}

type CatalogEntry struct {
	RegistrationID  string          `json:"registration_id"`
	Kind            string          `json:"kind"`
	Name            string          `json:"name"`
	CapabilityID    string          `json:"capability_id"`
	QualifiedName   string          `json:"qualified_name"`
	Description     string          `json:"description"`
	InputSchema     json.RawMessage `json:"input_schema,omitempty"`
	Tags            []string        `json:"tags"`
	ProtocolVersion string          `json:"protocol_version"`
	SnapshotDigest  string          `json:"snapshot_digest"`
}
type Catalog struct {
	SchemaVersion string         `json:"schema_version"`
	Entries       []CatalogEntry `json:"entries"`
	Truncated     bool           `json:"truncated"`
	NextCursor    string         `json:"next_cursor,omitempty"`
}
type catalogFilter struct {
	Kind, Query, Tag, After string
	Limit                   int
}

func parseCatalogFilter(r *http.Request) (catalogFilter, error) {
	query := r.URL.Query()
	f := catalogFilter{Kind: query.Get("kind"), Query: strings.ToLower(strings.TrimSpace(query.Get("q"))), Tag: query.Get("tag"), Limit: 128}
	for key, values := range query {
		if (key != "kind" && key != "q" && key != "tag" && key != "limit" && key != "cursor") || len(values) != 1 {
			return f, problem(400, "invalid discovery filter")
		}
	}
	if cursor := query.Get("cursor"); cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || len(raw) > 512 || len(raw) == 0 || strings.ContainsRune(string(raw), 0) {
			return f, problem(422, "invalid discovery cursor")
		}
		f.After = string(raw)
	}
	if f.Kind != "" && f.Kind != "mcp" && f.Kind != "a2a" {
		return f, problem(422, "kind must be mcp or a2a")
	}
	if len(f.Query) > 128 || !utf8.ValidString(f.Query) || strings.ContainsRune(f.Query, 0) || len(f.Tag) > 128 || !utf8.ValidString(f.Tag) || strings.ContainsRune(f.Tag, 0) {
		return f, problem(422, "invalid discovery query or tag")
	}
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 128 {
			return f, problem(422, "limit must be between 1 and 128")
		}
		f.Limit = n
	}
	return f, nil
}
func matchesCatalog(entry CatalogEntry, f catalogFilter) bool {
	if f.After != "" && entry.QualifiedName <= f.After {
		return false
	}
	if f.Kind != "" && f.Kind != entry.Kind {
		return false
	}
	if f.Tag != "" {
		found := false
		for _, tag := range entry.Tags {
			if tag == f.Tag {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return f.Query == "" || strings.Contains(strings.ToLower(entry.QualifiedName+" "+entry.Description+" "+strings.Join(entry.Tags, " ")), f.Query)
}
func (s *Server) catalog(ctx context.Context, f catalogFilter) (Catalog, error) {
	catalog := Catalog{SchemaVersion: "1", Entries: []CatalogEntry{}}
	payloadSize := 0
	rows, err := s.DB.Query(ctx, `SELECT `+registrationColumns+`,s.metadata FROM registrations r JOIN registration_snapshots s ON s.registration_id=r.id AND s.digest=r.snapshot_digest WHERE r.tenant_id=$1 AND r.enabled AND r.status='READY' AND r.discovered_at>NOW()-INTERVAL '15 minutes' ORDER BY (r.kind||'/'||r.name||'/') COLLATE "C",r.id`, s.Config.TenantID)
	if err != nil {
		return catalog, err
	}
	defer rows.Close()
	for rows.Next() {
		reg, err := scanRegistration(rows, true)
		if err != nil {
			return catalog, err
		}
		if reg.Snapshot == nil {
			continue
		}
		entries := registrationCapabilities(reg)
		for _, entry := range entries {
			if !matchesCatalog(entry, f) {
				continue
			}
			raw, _ := json.Marshal(entry)
			if len(catalog.Entries) == f.Limit || payloadSize+len(raw) > 240*1024 {
				catalog.Truncated = true
				if len(catalog.Entries) > 0 {
					catalog.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(catalog.Entries[len(catalog.Entries)-1].QualifiedName))
				}
				return catalog, nil
			}
			catalog.Entries = append(catalog.Entries, entry)
			payloadSize += len(raw) + 1
		}
	}
	return catalog, rows.Err()
}
func registrationCapabilities(reg Registration) []CatalogEntry {
	result := []CatalogEntry{}
	base := CatalogEntry{RegistrationID: reg.ID, Kind: reg.Kind, Name: reg.Name, Tags: reg.Tags, ProtocolVersion: reg.Snapshot.ProtocolVersion, SnapshotDigest: reg.SnapshotDigest}
	for _, tool := range reg.Snapshot.Tools {
		entry := base
		entry.CapabilityID = tool.Name
		entry.QualifiedName = reg.Kind + "/" + reg.Name + "/" + tool.Name
		entry.Description = tool.Description
		if len(tool.InputSchema) <= 8192 {
			entry.InputSchema = tool.InputSchema
		}
		result = append(result, entry)
	}
	for _, skill := range reg.Snapshot.Skills {
		entry := base
		entry.CapabilityID = skill.ID
		entry.QualifiedName = reg.Kind + "/" + reg.Name + "/" + skill.ID
		entry.Description = skill.Description
		all := append(append([]string{}, reg.Tags...), skill.Tags...)
		sort.Strings(all)
		entry.Tags = []string{}
		for _, tag := range all {
			if len(entry.Tags) == 32 {
				break
			}
			if len(tag) <= 128 && (len(entry.Tags) == 0 || entry.Tags[len(entry.Tags)-1] != tag) {
				entry.Tags = append(entry.Tags, tag)
			}
		}
		result = append(result, entry)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].QualifiedName < result[j].QualifiedName })
	return result
}
func (s *Server) discoverCatalog(w http.ResponseWriter, r *http.Request) error {
	f, err := parseCatalogFilter(r)
	if err != nil {
		return err
	}
	catalog, err := s.catalog(r.Context(), f)
	if err != nil {
		return err
	}
	write(w, 200, catalog)
	return nil
}
func (s *Server) resolveRegistration(w http.ResponseWriter, r *http.Request) error {
	reg, err := s.readRegistration(r.Context(), r.PathValue("registration"))
	if err != nil {
		return err
	}
	if !reg.Enabled || reg.Status != "READY" || reg.DiscoveredAt == nil || time.Since(*reg.DiscoveredAt) >= registryFreshness {
		return pgx.ErrNoRows
	}
	reg.CredentialRef = "" // Capability consumers can discover endpoints, never credential references.
	write(w, 200, reg)
	return nil
}
