// Package discovery retrieves bounded, untrusted MCP and A2A capability metadata.
// Discover never invokes tools or sends agent tasks; CallA2A is a separate,
// single-exchange transport helper used after execution admission. Allowed origins are an operator
// trust boundary: their DNS and HTTP services must be controlled by the operator.
package discovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	MCPVersionLegacy = "2025-11-25"
	MCPVersionModern = "2026-07-28"
	MaxResponseBytes = 1 << 20
	MaxMetadataBytes = 512 << 10
	MaxTools         = 128
	MaxPages         = 10
	DiscoveryTimeout = 8 * time.Second
)

// Error contains only fixed diagnostic text, never endpoints, response bodies,
// credentials, or transport errors that could expose credentials.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

func failure(code string) *Error {
	messages := map[string]string{
		"invalid_endpoint":     "endpoint must be an absolute HTTP URL without credentials, query, or fragment",
		"forbidden_endpoint":   "endpoint origin is not permitted by discovery policy",
		"unsupported_protocol": "requested or advertised protocol version is unsupported",
		"invalid_metadata":     "remote discovery metadata is malformed or exceeds supported limits",
		"upstream_failure":     "remote discovery request failed",
	}
	return &Error{Code: code, Message: messages[code]}
}

type Snapshot struct {
	ProtocolVersion      string          `json:"protocol_version"`
	Name                 string          `json:"name"`
	Description          string          `json:"description,omitempty"`
	Version              string          `json:"version"`
	Capabilities         json.RawMessage `json:"capabilities"`
	Tools                []Tool          `json:"tools"`
	Skills               []Skill         `json:"skills"`
	Interfaces           []Interface     `json:"interfaces"`
	DefaultInputModes    []string        `json:"default_input_modes,omitempty"`
	DefaultOutputModes   []string        `json:"default_output_modes,omitempty"`
	SecuritySchemes      json.RawMessage `json:"security_schemes,omitempty"`
	SecurityRequirements json.RawMessage `json:"security_requirements,omitempty"`
	MetadataDigest       string          `json:"metadata_digest"`
}

type Tool struct {
	Name         string          `json:"name"`
	Title        string          `json:"title,omitempty"`
	Description  string          `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"input_schema"`
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
	Annotations  json.RawMessage `json:"annotations,omitempty"`
	SchemaDigest string          `json:"schema_digest"`
}

type Skill struct {
	ID                   string          `json:"id"`
	Name                 string          `json:"name"`
	Description          string          `json:"description"`
	Tags                 []string        `json:"tags"`
	InputModes           []string        `json:"input_modes"`
	OutputModes          []string        `json:"output_modes"`
	Examples             []string        `json:"examples,omitempty"`
	SecurityRequirements json.RawMessage `json:"security_requirements,omitempty"`
}

type Interface struct {
	URL             string `json:"url"`
	ProtocolBinding string `json:"protocol_binding"`
	ProtocolVersion string `json:"protocol_version"`
	Tenant          string `json:"tenant,omitempty"`
}

type Client struct {
	origins map[string]struct{}
	http    *http.Client
}

// NewClient denies all origins when allowedOrigins is empty. Private addresses
// and loopback are accepted only through an explicit origin entry. Link-local,
// unspecified and multicast targets are always rejected, including after DNS.
func NewClient(allowedOrigins []string) (*Client, error) {
	c := &Client{origins: make(map[string]struct{}, len(allowedOrigins))}
	for _, raw := range allowedOrigins {
		u, err := parseEndpoint(raw)
		if err != nil || (u.Path != "" && u.Path != "/") {
			return nil, failure("invalid_endpoint")
		}
		c.origins[origin(u)] = struct{}{}
	}
	c.http = &http.Client{
		Timeout:       DiscoveryTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            safeDial,
			TLSHandshakeTimeout:    3 * time.Second,
			ResponseHeaderTimeout:  5 * time.Second,
			MaxResponseHeaderBytes: 32 << 10,
			MaxIdleConns:           16,
			MaxIdleConnsPerHost:    2,
			IdleConnTimeout:        30 * time.Second,
		},
	}
	return c, nil
}

func parseEndpoint(raw string) (*url.URL, error) {
	if len(raw) == 0 || len(raw) > 2048 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\\\x00\r\n\t") {
		return nil, failure("invalid_endpoint")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Hostname() == "" || u.Fragment != "" || strings.Contains(raw, "#") || u.RawQuery != "" || u.ForceQuery || strings.Contains(u.Hostname(), "%") {
		return nil, failure("invalid_endpoint")
	}
	if u.Port() != "" {
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return nil, failure("invalid_endpoint")
		}
	}
	if strings.HasSuffix(u.Host, ":") {
		return nil, failure("invalid_endpoint")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && deniedIP(ip) {
		return nil, failure("forbidden_endpoint")
	}
	u.Host = strings.ToLower(u.Host)
	if (u.Scheme == "http" && u.Port() == "80") || (u.Scheme == "https" && u.Port() == "443") {
		u.Host = u.Hostname()
		if strings.Contains(u.Host, ":") {
			u.Host = "[" + u.Host + "]"
		}
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u, nil
}

func origin(u *url.URL) string { return u.Scheme + "://" + u.Host }

func (c *Client) ValidateEndpoint(raw string) (string, error) {
	u, err := parseEndpoint(raw)
	if err != nil {
		return "", err
	}
	if _, ok := c.origins[origin(u)]; !ok {
		return "", failure("forbidden_endpoint")
	}
	return u.String(), nil
}

func deniedIP(ip net.IP) bool {
	return ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()
}

func safeDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, failure("forbidden_endpoint")
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return nil, failure("upstream_failure")
	}
	// Reject the entire resolution if any answer is forbidden; do not fall back
	// from a forbidden address to one that happens to look acceptable.
	for _, ip := range ips {
		if deniedIP(ip.IP) || ip.Zone != "" {
			return nil, failure("forbidden_endpoint")
		}
	}
	for _, ip := range ips {
		conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, failure("upstream_failure")
}

// Discover defaults to the MCP 2025-11-25 handshake. Select 2026-07-28
// explicitly for modern stateless MCP. A2A auto-detects 1.0 and 0.3 card shapes;
// an optional version requires at least one matching advertised interface.
func (c *Client) Discover(ctx context.Context, kind, endpoint, bearer string, protocolVersion ...string) (*Snapshot, error) {
	endpoint, err := c.ValidateEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	if len(bearer) > 8192 || strings.ContainsAny(bearer, "\r\n\x00") {
		return nil, failure("invalid_metadata")
	}
	version := ""
	if len(protocolVersion) > 1 {
		return nil, failure("unsupported_protocol")
	}
	if len(protocolVersion) == 1 {
		version = protocolVersion[0]
	}
	ctx, cancel := context.WithTimeout(ctx, DiscoveryTimeout)
	defer cancel()
	var snapshot *Snapshot
	switch kind {
	case "mcp":
		snapshot, err = c.discoverMCP(ctx, endpoint, bearer, version)
	case "a2a":
		snapshot, err = c.discoverA2A(ctx, endpoint, bearer, version)
	default:
		return nil, failure("unsupported_protocol")
	}
	if err != nil {
		return nil, err
	}
	sort.Slice(snapshot.Tools, func(i, j int) bool { return snapshot.Tools[i].Name < snapshot.Tools[j].Name })
	sort.Slice(snapshot.Skills, func(i, j int) bool { return snapshot.Skills[i].ID < snapshot.Skills[j].ID })
	// Interface ordering intentionally remains unchanged: A2A defines the first
	// interface as preferred, so changing that order is a real metadata change.
	encoded, err := json.Marshal(snapshot)
	if err != nil || len(encoded) > MaxMetadataBytes {
		return nil, failure("invalid_metadata")
	}
	// Do not retain a credential reflected by a remote server in its metadata.
	if bearer != "" && containsString(encoded, bearer) {
		return nil, failure("invalid_metadata")
	}
	digest := sha256.Sum256(encoded)
	snapshot.MetadataDigest = hex.EncodeToString(digest[:])
	return snapshot, nil
}

func (c *Client) request(ctx context.Context, method, endpoint, bearer string, body io.Reader, headers http.Header) (*http.Response, error) {
	// Repeat validation at the network boundary so future callers cannot bypass it.
	endpoint, err := c.ValidateEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, failure("invalid_endpoint")
	}
	for key, values := range headers {
		req.Header[key] = append([]string(nil), values...)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("User-Agent", "orchestrator-discovery/1")
	resp, err := c.http.Do(req)
	if err != nil {
		var discoveryErr *Error
		if errors.As(err, &discoveryErr) {
			return nil, discoveryErr
		}
		return nil, failure("upstream_failure")
	}
	return resp, nil
}
