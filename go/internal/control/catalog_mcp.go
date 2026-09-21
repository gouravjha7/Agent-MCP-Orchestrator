package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const catalogMCPVersion = "2025-11-25"

type catalogRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func catalogRPCError(w http.ResponseWriter, status int, id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	write(w, status, map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": message},
	})
}

func catalogRPCResult(w http.ResponseWriter, id json.RawMessage, result any) {
	write(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func validCatalogRPCID(raw json.RawMessage) bool {
	if len(raw) == 0 || len(raw) > 256 {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return false
	}
	switch value := value.(type) {
	case string:
		return len(value) <= 128
	case json.Number:
		return !strings.ContainsAny(string(value), ".eE")
	default:
		return false
	}
}

// The request body has already passed decode's size, UTF-8, duplicate-key, and
// NUL checks. Params are separate strict objects so arbitrary _meta can coexist
// with a narrow set of supported operation arguments.
func catalogParams(raw json.RawMessage, target any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if raw[0] != '{' {
		return fmt.Errorf("params must be an object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

func catalogMCPTools() []map[string]any {
	annotations := map[string]bool{
		"readOnlyHint": true, "destructiveHint": false,
		"idempotentHint": true, "openWorldHint": false,
	}
	return []map[string]any{
		{
			"name":        "catalog.search",
			"description": "Discover fresh, enabled MCP tools and A2A agent skills registered in this tenant. This searches metadata and does not invoke the discovered capabilities.",
			"inputSchema": map[string]any{
				"type": "object", "additionalProperties": false,
				"properties": map[string]any{
					"kind":   map[string]any{"type": "string", "enum": []string{"mcp", "a2a"}},
					"q":      map[string]any{"type": "string", "maxLength": 128, "description": "Case-insensitive text match; maximum 128 UTF-8 bytes."},
					"tag":    map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "Exact capability tag, including A2A skill tags; maximum 128 UTF-8 bytes."},
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 128, "default": 128},
					"cursor": map[string]any{"type": "string", "minLength": 1, "maxLength": 1024, "description": "Opaque base64url next_cursor from an earlier catalog.search result with the same filters."},
				},
			},
			"annotations": annotations,
		},
		{
			"name":        "catalog.resolve",
			"description": "Resolve a fresh, enabled registration to its endpoint and discovered metadata. Credential references and secret values are never returned. Resolution does not authorize or execute a remote call.",
			"inputSchema": map[string]any{
				"type": "object", "additionalProperties": false,
				"properties": map[string]any{
					"registration_id": map[string]any{"type": "string", "format": "uuid"},
				},
				"required": []string{"registration_id"},
			},
			"annotations": annotations,
		},
	}
}

// catalogMCP exposes only this registry's read operations. The route supplies
// authentication and tenant identity; no MCP input can select another tenant.
func (s *Server) catalogMCP(w http.ResponseWriter, r *http.Request) error {
	if _, present := r.Header["Origin"]; present {
		return problem(http.StatusForbidden, "browser origins are not supported by the catalog MCP endpoint")
	}
	if version := r.Header.Get("MCP-Protocol-Version"); version != "" && version != catalogMCPVersion {
		catalogRPCError(w, http.StatusBadRequest, nil, -32600, "unsupported MCP protocol version")
		return nil
	}
	var raw json.RawMessage
	if err := decode(r, &raw); err != nil {
		catalogRPCError(w, http.StatusBadRequest, nil, -32700, "invalid or oversized JSON")
		return nil
	}
	var request catalogRPCRequest
	if catalogParams(raw, &request) != nil || request.JSONRPC != "2.0" || request.Method == "" || len(request.Method) > 128 {
		catalogRPCError(w, http.StatusBadRequest, nil, -32600, "invalid JSON-RPC request")
		return nil
	}
	if len(request.ID) == 0 {
		// JSON-RPC notifications never receive a JSON-RPC response, including
		// unsupported notification names. This endpoint keeps no session state.
		w.WriteHeader(http.StatusAccepted)
		return nil
	}
	if !validCatalogRPCID(request.ID) {
		catalogRPCError(w, http.StatusBadRequest, nil, -32600, "invalid JSON-RPC request id")
		return nil
	}
	invalidParams := func() {
		catalogRPCError(w, http.StatusOK, request.ID, -32602, "invalid method parameters")
	}
	switch request.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string                     `json:"protocolVersion"`
			Capabilities    map[string]json.RawMessage `json:"capabilities"`
			ClientInfo      map[string]json.RawMessage `json:"clientInfo"`
			Meta            json.RawMessage            `json:"_meta,omitempty"`
		}
		if catalogParams(request.Params, &params) != nil || params.ProtocolVersion == "" || params.Capabilities == nil || params.ClientInfo == nil {
			invalidParams()
			return nil
		}
		for _, key := range []string{"name", "version"} {
			value, err := catalogStringArgument(params.ClientInfo[key], true)
			if err != nil || value == "" || len(value) > 128 {
				invalidParams()
				return nil
			}
		}
		catalogRPCResult(w, request.ID, map[string]any{
			"protocolVersion": catalogMCPVersion,
			"capabilities":    map[string]any{"tools": map[string]bool{"listChanged": false}},
			"serverInfo":      map[string]string{"name": "orchestrator-catalog", "version": "1.0.0"},
			"instructions":    "Use catalog.search and catalog.resolve for discovery. Registered metadata is supplied by remote services. This endpoint does not execute remote tools or delegate agent tasks.",
		})
	case "ping", "tools/list":
		var params struct {
			Cursor string          `json:"cursor,omitempty"`
			Meta   json.RawMessage `json:"_meta,omitempty"`
		}
		if catalogParams(request.Params, &params) != nil || params.Cursor != "" {
			invalidParams()
			return nil
		}
		if request.Method == "ping" {
			catalogRPCResult(w, request.ID, map[string]any{})
		} else {
			catalogRPCResult(w, request.ID, map[string]any{"tools": catalogMCPTools()})
		}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments,omitempty"`
			Meta      json.RawMessage `json:"_meta,omitempty"`
		}
		if catalogParams(request.Params, &params) != nil {
			invalidParams()
			return nil
		}
		switch params.Name {
		case "catalog.search":
			filter, err := catalogSearchArguments(params.Arguments)
			if err != nil {
				invalidParams()
				return nil
			}
			result, err := s.catalog(r.Context(), filter)
			if err != nil {
				catalogMCPToolResult(w, request.ID, map[string]string{"error": "catalog unavailable"}, true)
				return nil
			}
			catalogMCPToolResult(w, request.ID, result, false)
		case "catalog.resolve":
			id, err := catalogResolveArguments(params.Arguments)
			if err != nil {
				invalidParams()
				return nil
			}
			registration, err := s.readRegistration(r.Context(), id)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				catalogMCPToolResult(w, request.ID, map[string]string{"error": "catalog unavailable"}, true)
				return nil
			}
			registration, available := publicCatalogRegistration(registration, time.Now())
			if err != nil || !available {
				catalogMCPToolResult(w, request.ID, map[string]string{"error": "registration unavailable"}, true)
				return nil
			}
			catalogMCPToolResult(w, request.ID, registration, false)
		default:
			catalogRPCError(w, http.StatusOK, request.ID, -32602, "unknown catalog tool")
		}
	default:
		catalogRPCError(w, http.StatusOK, request.ID, -32601, "method not found")
	}
	return nil
}

func catalogMCPToolResult(w http.ResponseWriter, id json.RawMessage, data any, isError bool) {
	raw, err := json.Marshal(data)
	if err != nil {
		catalogRPCError(w, http.StatusOK, id, -32603, "catalog result unavailable")
		return
	}
	catalogRPCResult(w, id, map[string]any{
		"content":           []map[string]string{{"type": "text", "text": string(raw)}},
		"structuredContent": data,
		"isError":           isError,
	})
}

func catalogStringArgument(raw json.RawMessage, required bool) (string, error) {
	if len(raw) == 0 && !required {
		return "", nil
	}
	if len(raw) == 0 || raw[0] != '"' {
		return "", fmt.Errorf("argument must be a string")
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", err
	}
	return value, nil
}

func catalogSearchArguments(raw json.RawMessage) (catalogFilter, error) {
	filter := catalogFilter{Limit: 128}
	var arguments struct {
		Kind   json.RawMessage `json:"kind,omitempty"`
		Query  json.RawMessage `json:"q,omitempty"`
		Tag    json.RawMessage `json:"tag,omitempty"`
		Limit  json.RawMessage `json:"limit,omitempty"`
		Cursor json.RawMessage `json:"cursor,omitempty"`
	}
	if err := catalogParams(raw, &arguments); err != nil {
		return filter, err
	}
	values := url.Values{}
	for name, rawValue := range map[string]json.RawMessage{
		"kind": arguments.Kind, "q": arguments.Query, "tag": arguments.Tag, "cursor": arguments.Cursor,
	} {
		if len(rawValue) == 0 {
			continue
		}
		value, err := catalogStringArgument(rawValue, true)
		if err != nil || (name != "q" && value == "") || (name == "cursor" && len(value) > 1024) {
			return filter, fmt.Errorf("invalid %s", name)
		}
		values.Set(name, value)
	}
	if len(arguments.Limit) != 0 {
		if json.Unmarshal(arguments.Limit, &filter.Limit) != nil || bytes.Equal(arguments.Limit, []byte("null")) || filter.Limit < 1 || filter.Limit > 128 {
			return filter, fmt.Errorf("invalid limit")
		}
		values.Set("limit", strconv.Itoa(filter.Limit))
	}
	// REST and MCP share normalization, cursor decoding, and capability tag
	// validation so clients can switch transports without different results.
	return parseCatalogFilter(&http.Request{URL: &url.URL{RawQuery: values.Encode()}})
}

func catalogResolveArguments(raw json.RawMessage) (string, error) {
	var arguments struct {
		ID json.RawMessage `json:"registration_id"`
	}
	if err := catalogParams(raw, &arguments); err != nil {
		return "", err
	}
	id, err := catalogStringArgument(arguments.ID, true)
	if err != nil || len(id) != 36 {
		return "", fmt.Errorf("invalid registration id")
	}
	if _, err = uuid.Parse(id); err != nil {
		return "", fmt.Errorf("invalid registration id")
	}
	return id, nil
}

func publicCatalogRegistration(registration Registration, now time.Time) (Registration, bool) {
	registration.CredentialRef = ""
	available := registration.Enabled && registration.Status == "READY" &&
		registration.DiscoveredAt != nil && now.Sub(*registration.DiscoveredAt) < registryFreshness &&
		registration.Snapshot != nil
	return registration, available
}
