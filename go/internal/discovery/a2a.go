package discovery

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"sort"
)

type agentInterface struct {
	URL             string `json:"url"`
	ProtocolBinding string `json:"protocolBinding"`
	ProtocolVersion string `json:"protocolVersion"`
	Tenant          string `json:"tenant"`
	Transport       string `json:"transport"` // 0.3 additionalInterfaces
}

type agentCard struct {
	Name                 string           `json:"name"`
	Description          string           `json:"description"`
	Version              string           `json:"version"`
	Capabilities         json.RawMessage  `json:"capabilities"`
	DefaultInputModes    []string         `json:"defaultInputModes"`
	DefaultOutputModes   []string         `json:"defaultOutputModes"`
	SecuritySchemes      json.RawMessage  `json:"securitySchemes"`
	SecurityRequirements json.RawMessage  `json:"securityRequirements"`
	Security             json.RawMessage  `json:"security"` // 0.3
	SupportedInterfaces  []agentInterface `json:"supportedInterfaces"`
	ProtocolVersion      string           `json:"protocolVersion"`      // 0.3
	URL                  string           `json:"url"`                  // 0.3
	PreferredTransport   string           `json:"preferredTransport"`   // 0.3
	AdditionalInterfaces []agentInterface `json:"additionalInterfaces"` // 0.3
	Skills               []struct {
		ID                   string          `json:"id"`
		Name                 string          `json:"name"`
		Description          string          `json:"description"`
		Tags                 []string        `json:"tags"`
		InputModes           []string        `json:"inputModes"`
		OutputModes          []string        `json:"outputModes"`
		Examples             []string        `json:"examples"`
		SecurityRequirements json.RawMessage `json:"securityRequirements"`
		Security             json.RawMessage `json:"security"`
	} `json:"skills"`
}

func (c *Client) discoverA2A(ctx context.Context, endpoint, bearer, requestedVersion string) (*Snapshot, error) {
	requestedVersion = normalizeA2AVersion(requestedVersion)
	if requestedVersion != "" && requestedVersion != "1.0" && requestedVersion != "0.3" {
		return nil, failure("unsupported_protocol")
	}
	response, err := c.request(ctx, http.MethodGet, endpoint, bearer, nil, http.Header{"Accept": {"application/json"}})
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, failure("upstream_failure")
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return nil, failure("invalid_metadata")
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, failure("upstream_failure")
	}
	if len(raw) > MaxResponseBytes {
		return nil, failure("invalid_metadata")
	}
	var card agentCard
	if err := safeJSON(raw, &card); err != nil {
		return nil, err
	}
	if !validText(card.Name, 1, 128) || !validText(card.Description, 1, 8192) || !validText(card.Version, 1, 128) || !validStrings(card.DefaultInputModes, 1, 32, 128) || !validStrings(card.DefaultOutputModes, 1, 32, 128) || card.Skills == nil || len(card.Skills) > 128 {
		return nil, failure("invalid_metadata")
	}
	snapshot := &Snapshot{
		Name: card.Name, Description: card.Description, Version: card.Version,
		Tools: []Tool{}, Skills: []Skill{}, Interfaces: []Interface{},
		DefaultInputModes: sortedUnique(card.DefaultInputModes), DefaultOutputModes: sortedUnique(card.DefaultOutputModes),
	}
	snapshot.Capabilities, err = canonicalJSON(card.Capabilities, true, true)
	if err != nil {
		return nil, err
	}
	snapshot.SecuritySchemes, err = canonicalJSON(card.SecuritySchemes, false, true)
	if err != nil {
		return nil, err
	}
	interfaces := card.SupportedInterfaces
	legacy := false
	if len(interfaces) == 0 {
		legacy = true
		version := normalizeA2AVersion(card.ProtocolVersion)
		if version != "0.3" {
			return nil, failure("unsupported_protocol")
		}
		transport := card.PreferredTransport
		if transport == "" {
			transport = "JSONRPC"
		}
		interfaces = []agentInterface{{URL: card.URL, ProtocolBinding: transport, ProtocolVersion: version}}
		for _, additional := range card.AdditionalInterfaces {
			interfaces = append(interfaces, agentInterface{URL: additional.URL, ProtocolBinding: additional.Transport, ProtocolVersion: version})
		}
	} else if card.ProtocolVersion != "" || card.URL != "" || len(card.AdditionalInterfaces) > 0 || card.PreferredTransport != "" {
		// Reject ambiguous documents that mix two incompatible card shapes.
		return nil, failure("invalid_metadata")
	}
	if len(interfaces) > 16 {
		return nil, failure("invalid_metadata")
	}
	seenInterfaces := map[string]bool{}
	for _, incoming := range interfaces {
		version := normalizeA2AVersion(incoming.ProtocolVersion)
		if version != "1.0" && version != "0.3" {
			return nil, failure("unsupported_protocol")
		}
		if !validText(incoming.ProtocolBinding, 1, 256) || !validText(incoming.Tenant, 0, 256) {
			return nil, failure("invalid_metadata")
		}
		endpoint, err := c.ValidateEndpoint(incoming.URL)
		if err != nil {
			return nil, err
		}
		value := Interface{URL: endpoint, ProtocolBinding: incoming.ProtocolBinding, ProtocolVersion: version, Tenant: incoming.Tenant}
		encoded, _ := json.Marshal(value)
		if seenInterfaces[string(encoded)] {
			continue
		}
		seenInterfaces[string(encoded)] = true
		snapshot.Interfaces = append(snapshot.Interfaces, value)
		if snapshot.ProtocolVersion == "" && (requestedVersion == "" || version == requestedVersion) {
			snapshot.ProtocolVersion = version
		}
	}
	if snapshot.ProtocolVersion == "" {
		return nil, failure("unsupported_protocol")
	}
	security := card.SecurityRequirements
	if legacy {
		security = card.Security
	}
	snapshot.SecurityRequirements, err = securityRequirements(security)
	if err != nil {
		return nil, err
	}
	seenSkills := map[string]bool{}
	for _, incoming := range card.Skills {
		if !validText(incoming.ID, 1, 256) || !validText(incoming.Name, 1, 256) || !validText(incoming.Description, 1, 8192) || incoming.Tags == nil || !validStrings(incoming.Tags, 0, 32, 128) || !validStrings(incoming.Examples, 0, 32, 2048) || seenSkills[incoming.ID] {
			return nil, failure("invalid_metadata")
		}
		seenSkills[incoming.ID] = true
		inputModes, outputModes := incoming.InputModes, incoming.OutputModes
		if inputModes == nil {
			inputModes = card.DefaultInputModes
		}
		if outputModes == nil {
			outputModes = card.DefaultOutputModes
		}
		if !validStrings(inputModes, 1, 32, 128) || !validStrings(outputModes, 1, 32, 128) {
			return nil, failure("invalid_metadata")
		}
		security := incoming.SecurityRequirements
		if legacy {
			security = incoming.Security
		}
		requirements, err := securityRequirements(security)
		if err != nil {
			return nil, err
		}
		snapshot.Skills = append(snapshot.Skills, Skill{
			ID: incoming.ID, Name: incoming.Name, Description: incoming.Description,
			Tags: sortedUnique(incoming.Tags), InputModes: sortedUnique(inputModes), OutputModes: sortedUnique(outputModes),
			Examples: incoming.Examples, SecurityRequirements: requirements,
		})
	}
	return snapshot, nil
}

func normalizeA2AVersion(version string) string {
	// 0.3 cards commonly advertise the release version, whereas 1.0 uses
	// major.minor protocol versions. Both normalize to explicit supported minors.
	if version == "0.3.0" {
		return "0.3"
	}
	if version == "1.0.0" {
		return "1.0"
	}
	return version
}

func securityRequirements(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var requirements []map[string]json.RawMessage
	if err := safeJSON(raw, &requirements); err != nil || requirements == nil || len(requirements) > 32 {
		return nil, failure("invalid_metadata")
	}
	return canonicalJSON(raw, true, false)
}

func sortedUnique(values []string) []string {
	result := append([]string{}, values...)
	sort.Strings(result)
	if len(result) == 0 {
		return result
	}
	n := 1
	for _, value := range result[1:] {
		if value != result[n-1] {
			result[n] = value
			n++
		}
	}
	return result[:n]
}
