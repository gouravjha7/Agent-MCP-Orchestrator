package discovery

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code int `json:"code"`
	} `json:"error"`
}

type mcpSession struct {
	client    *Client
	endpoint  string
	bearer    string
	version   string
	sessionID string
	sequence  int
}

func (c *Client) discoverMCP(ctx context.Context, endpoint, bearer, version string) (*Snapshot, error) {
	if version == "" {
		version = MCPVersionLegacy
	}
	if version != MCPVersionLegacy && version != MCPVersionModern {
		return nil, failure("unsupported_protocol")
	}
	session := &mcpSession{client: c, endpoint: endpoint, bearer: bearer, version: version}
	defer session.close(ctx)
	snapshot := &Snapshot{ProtocolVersion: version, Tools: []Tool{}, Skills: []Skill{}, Interfaces: []Interface{}}
	var capabilities json.RawMessage
	if version == MCPVersionModern {
		raw, err := session.call(ctx, "server/discover", map[string]any{})
		if err != nil {
			return nil, err
		}
		var result struct {
			ResultType        string                     `json:"resultType"`
			SupportedVersions []string                   `json:"supportedVersions"`
			Capabilities      json.RawMessage            `json:"capabilities"`
			Meta              map[string]json.RawMessage `json:"_meta"`
		}
		if err := safeJSON(raw, &result); err != nil {
			return nil, err
		}
		if result.ResultType != "complete" || len(result.SupportedVersions) > 32 {
			return nil, failure("invalid_metadata")
		}
		found := false
		for _, advertised := range result.SupportedVersions {
			if advertised == version {
				found = true
			}
		}
		if !found {
			return nil, failure("unsupported_protocol")
		}
		var info struct {
			Name        string `json:"name"`
			Version     string `json:"version"`
			Description string `json:"description"`
		}
		if value := result.Meta["io.modelcontextprotocol/serverInfo"]; len(value) > 0 {
			if err := safeJSON(value, &info); err != nil {
				return nil, err
			}
			if !validText(info.Name, 1, 128) || !validText(info.Version, 1, 128) {
				return nil, failure("invalid_metadata")
			}
		}
		// Modern serverInfo is optional. A stable display fallback carries no
		// claim of verified identity and is never used for authorization.
		if info.Name == "" {
			info.Name = "MCP server"
		}
		if info.Version == "" {
			info.Version = "unspecified"
		}
		snapshot.Name, snapshot.Version, snapshot.Description = info.Name, info.Version, info.Description
		capabilities = result.Capabilities
	} else {
		raw, err := session.call(ctx, "initialize", map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "orchestrator-discovery", "version": "1.0.0"},
		})
		if err != nil {
			return nil, err
		}
		var result struct {
			ProtocolVersion string          `json:"protocolVersion"`
			Capabilities    json.RawMessage `json:"capabilities"`
			ServerInfo      struct {
				Name        string `json:"name"`
				Version     string `json:"version"`
				Description string `json:"description"`
			} `json:"serverInfo"`
		}
		if err := safeJSON(raw, &result); err != nil {
			return nil, err
		}
		if result.ProtocolVersion != version {
			return nil, failure("unsupported_protocol")
		}
		if !validText(result.ServerInfo.Name, 1, 128) || !validText(result.ServerInfo.Version, 1, 128) {
			return nil, failure("invalid_metadata")
		}
		snapshot.Name, snapshot.Version, snapshot.Description = result.ServerInfo.Name, result.ServerInfo.Version, result.ServerInfo.Description
		capabilities = result.Capabilities
		if err := session.notifyInitialized(ctx); err != nil {
			return nil, err
		}
	}
	if !validText(snapshot.Description, 0, 8192) {
		return nil, failure("invalid_metadata")
	}
	var err error
	snapshot.Capabilities, err = canonicalJSON(capabilities, true, true)
	if err != nil {
		return nil, err
	}
	var capabilityMap map[string]json.RawMessage
	if err := safeJSON(capabilities, &capabilityMap); err != nil {
		return nil, err
	}
	toolsCapability, hasTools := capabilityMap["tools"]
	if !hasTools {
		return snapshot, nil
	}
	if _, err := canonicalJSON(toolsCapability, true, true); err != nil {
		return nil, err
	}
	seenNames, seenCursors := map[string]bool{}, map[string]bool{}
	cursor := ""
	for page := 0; page < MaxPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := session.call(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var result struct {
			ResultType string `json:"resultType"`
			Tools      []struct {
				Name         string          `json:"name"`
				Title        string          `json:"title"`
				Description  string          `json:"description"`
				InputSchema  json.RawMessage `json:"inputSchema"`
				OutputSchema json.RawMessage `json:"outputSchema"`
				Annotations  json.RawMessage `json:"annotations"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := safeJSON(raw, &result); err != nil {
			return nil, err
		}
		if result.Tools == nil || (version == MCPVersionModern && result.ResultType != "complete") || len(seenNames)+len(result.Tools) > MaxTools {
			return nil, failure("invalid_metadata")
		}
		for _, incoming := range result.Tools {
			if !validText(incoming.Name, 1, 256) || !validText(incoming.Title, 0, 512) || !validText(incoming.Description, 0, 8192) || seenNames[incoming.Name] {
				return nil, failure("invalid_metadata")
			}
			seenNames[incoming.Name] = true
			tool := Tool{Name: incoming.Name, Title: incoming.Title, Description: incoming.Description}
			tool.InputSchema, err = schema(incoming.InputSchema, true)
			if err != nil {
				return nil, err
			}
			tool.OutputSchema, err = schema(incoming.OutputSchema, false)
			if err != nil {
				return nil, err
			}
			tool.Annotations, err = canonicalJSON(incoming.Annotations, false, true)
			if err != nil || len(tool.Annotations) > 16384 {
				return nil, failure("invalid_metadata")
			}
			if version == MCPVersionModern && !validHeaderAnnotations(tool.InputSchema) {
				// The modern HTTP transport requires clients to exclude invalid
				// header-mirroring definitions from tools/list discovery results.
				continue
			}
			encoded, _ := json.Marshal(struct {
				Input  json.RawMessage `json:"input"`
				Output json.RawMessage `json:"output,omitempty"`
			}{tool.InputSchema, tool.OutputSchema})
			digest := sha256.Sum256(encoded)
			tool.SchemaDigest = hex.EncodeToString(digest[:])
			snapshot.Tools = append(snapshot.Tools, tool)
		}
		cursor = result.NextCursor
		if cursor == "" {
			return snapshot, nil
		}
		if !validText(cursor, 1, 1024) || seenCursors[cursor] {
			return nil, failure("invalid_metadata")
		}
		seenCursors[cursor] = true
	}
	return nil, failure("invalid_metadata")
}

func schema(raw json.RawMessage, required bool) (json.RawMessage, error) {
	if len(raw) == 0 && !required {
		return nil, nil
	}
	if len(raw) > 64<<10 {
		return nil, failure("invalid_metadata")
	}
	canonical, err := canonicalJSON(raw, true, true)
	if err != nil {
		return nil, err
	}
	var value map[string]any
	if err := safeJSON(canonical, &value); err != nil {
		return nil, err
	}
	if value["type"] != "object" {
		return nil, failure("invalid_metadata")
	}
	// Schemas are retained as data. No references are fetched or compiled.
	return canonical, nil
}

func (s *mcpSession) headers(method string) http.Header {
	headers := http.Header{"Accept": {"application/json, text/event-stream"}, "Content-Type": {"application/json"}}
	if method != "initialize" {
		headers.Set("MCP-Protocol-Version", s.version)
	}
	if s.version == MCPVersionModern {
		headers.Set("Mcp-Method", method)
	}
	if s.sessionID != "" {
		headers.Set("MCP-Session-Id", s.sessionID)
	}
	return headers
}

func (s *mcpSession) call(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	s.sequence++
	id := "discovery-" + strconv.Itoa(s.sequence)
	if s.version == MCPVersionModern {
		params["_meta"] = map[string]any{
			"io.modelcontextprotocol/protocolVersion":    s.version,
			"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "orchestrator-discovery", "version": "1.0.0"},
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	response, err := s.client.request(ctx, http.MethodPost, s.endpoint, s.bearer, bytes.NewReader(body), s.headers(method))
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if method == "initialize" && response.StatusCode == http.StatusOK {
		sessionID := response.Header.Get("MCP-Session-Id")
		if len(sessionID) > 256 {
			return nil, failure("invalid_metadata")
		}
		for _, char := range sessionID {
			if char < 0x21 || char > 0x7e {
				return nil, failure("invalid_metadata")
			}
		}
		s.sessionID = sessionID
	}
	if response.StatusCode != http.StatusOK {
		// Parse only the protocol error code; never surface error messages/data.
		if response.StatusCode == http.StatusBadRequest {
			limited, _ := io.ReadAll(io.LimitReader(response.Body, 16385))
			var envelope rpcEnvelope
			if len(limited) <= 16384 && safeJSON(limited, &envelope) == nil && envelope.Error != nil && envelope.Error.Code == -32022 {
				return nil, failure("unsupported_protocol")
			}
		}
		return nil, failure("upstream_failure")
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil {
		return nil, failure("invalid_metadata")
	}
	switch mediaType {
	case "application/json":
		raw, err := io.ReadAll(io.LimitReader(response.Body, MaxResponseBytes+1))
		if err != nil {
			return nil, failure("upstream_failure")
		}
		if len(raw) > MaxResponseBytes {
			return nil, failure("invalid_metadata")
		}
		result, final, err := parseRPC(raw, id)
		if err != nil {
			return nil, err
		}
		if !final {
			return nil, failure("invalid_metadata")
		}
		return result, nil
	case "text/event-stream":
		return readSSE(response.Body, id)
	default:
		return nil, failure("invalid_metadata")
	}
}

func parseRPC(raw []byte, id string) (json.RawMessage, bool, error) {
	var envelope rpcEnvelope
	if err := safeJSON(raw, &envelope); err != nil {
		return nil, false, err
	}
	if envelope.JSONRPC != "2.0" {
		return nil, false, failure("invalid_metadata")
	}
	if len(envelope.ID) == 0 && strings.HasPrefix(envelope.Method, "notifications/") && envelope.Error == nil && len(envelope.Result) == 0 {
		return nil, false, nil
	}
	var receivedID string
	if json.Unmarshal(envelope.ID, &receivedID) != nil || receivedID != id || envelope.Method != "" {
		return nil, false, failure("invalid_metadata")
	}
	if envelope.Error != nil {
		if len(envelope.Result) != 0 {
			return nil, false, failure("invalid_metadata")
		}
		if envelope.Error.Code == -32022 {
			return nil, false, failure("unsupported_protocol")
		}
		return nil, false, failure("upstream_failure")
	}
	if len(envelope.Result) == 0 || bytes.Equal(bytes.TrimSpace(envelope.Result), []byte("null")) {
		return nil, false, failure("invalid_metadata")
	}
	return envelope.Result, true, nil
}

func readSSE(reader io.Reader, id string) (json.RawMessage, error) {
	limited := &io.LimitedReader{R: reader, N: MaxResponseBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), MaxResponseBytes+1)
	data := []string{}
	events := 0
	flush := func() (json.RawMessage, bool, error) {
		if len(data) == 0 {
			return nil, false, nil
		}
		events++
		if events > 128 {
			return nil, false, failure("invalid_metadata")
		}
		raw := strings.Join(data, "\n")
		data = nil
		return parseRPC([]byte(raw), id)
	}
	for scanner.Scan() {
		if limited.N <= 0 {
			return nil, failure("invalid_metadata")
		}
		line := scanner.Text()
		if line == "" {
			result, final, err := flush()
			if err != nil {
				return nil, err
			}
			if final {
				return result, nil
			}
		} else if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		} else if line == "data" {
			data = append(data, "")
		}
		// SSE comments and event/id/retry fields are transport metadata.
	}
	if scanner.Err() != nil || limited.N <= 0 {
		return nil, failure("invalid_metadata")
	}
	if result, final, err := flush(); err != nil {
		return nil, err
	} else if final {
		return result, nil
	}
	return nil, failure("invalid_metadata")
}

func (s *mcpSession) notifyInitialized(ctx context.Context) error {
	body := strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	response, err := s.client.request(ctx, http.MethodPost, s.endpoint, s.bearer, body, s.headers("notifications/initialized"))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		return failure("upstream_failure")
	}
	return nil
}

func (s *mcpSession) close(ctx context.Context) {
	if s.sessionID == "" || ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	response, err := s.client.request(ctx, http.MethodDelete, s.endpoint, s.bearer, nil, s.headers(""))
	if err == nil {
		response.Body.Close()
	}
}

func validHeaderAnnotations(raw json.RawMessage) bool {
	var root any
	if json.Unmarshal(raw, &root) != nil {
		return false
	}
	seen := map[string]bool{}
	var walk func(any, bool, bool) bool
	walk = func(value any, reachable, property bool) bool {
		switch node := value.(type) {
		case map[string]any:
			if annotation, exists := node["x-mcp-header"]; exists {
				name, ok := annotation.(string)
				if !reachable || !property || !ok || name == "" || seen[strings.ToLower(name)] {
					return false
				}
				for _, char := range name {
					if !((char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || strings.ContainsRune("!#$%&'*+-.^_`|~", char)) {
						return false
					}
				}
				if node["type"] != "string" && node["type"] != "integer" && node["type"] != "boolean" {
					return false
				}
				seen[strings.ToLower(name)] = true
			}
			for key, child := range node {
				if key == "properties" {
					properties, ok := child.(map[string]any)
					if !ok {
						return false
					}
					for _, schema := range properties {
						if !walk(schema, reachable, true) {
							return false
						}
					}
				} else if key != "x-mcp-header" {
					if !walk(child, false, false) {
						return false
					}
				}
			}
		case []any:
			for _, child := range node {
				if !walk(child, false, false) {
					return false
				}
			}
		}
		return true
	}
	return walk(root, true, false)
}
