package defs

import (
	"encoding/json"
	"net"
	"net/netip"
	"strings"
	"unicode"
)

var (
	// values to be filled in by build script
	BuildDate   string
	ProgName    string
	ProgVersion string
	// UserAgent names the platform as well as the program; see buildUserAgent.
	UserAgent = buildUserAgent()
)

// GetIPResults represents the returned JSON from backend server's getIP.php endpoint
type GetIPResult struct {
	ProcessedString string          `json:"processedString"`
	RawISPInfo      json.RawMessage `json:"rawIspInfo"`
}

// IPInfoResponse represents the returned JSON from IPInfo.io's API
type IPInfoResponse struct {
	IP           string `json:"ip"`
	Hostname     string `json:"hostname"`
	City         string `json:"city"`
	Region       string `json:"region"`
	Country      string `json:"country"`
	Location     string `json:"loc"`
	Organization string `json:"org"`
	Postal       string `json:"postal"`
	Timezone     string `json:"timezone"`
	Readme       string `json:"readme,omitempty"`
}

// IP returns the client IP address, preferring rawIspInfo and falling
// back to the one processedString begins with.
func (g *GetIPResult) IP() string {
	var info IPInfoResponse
	if len(g.RawISPInfo) > 0 {
		json.Unmarshal(g.RawISPInfo, &info)
	}
	if info.IP != "" {
		return info.IP
	}
	return leadingAddress(g.ProcessedString)
}

// leadingAddress returns the IP address a text begins with, or "". It can be
// in brackets, and a zone, a port or the addresses of proxies can follow it.
func leadingAddress(text string) string {
	text = strings.TrimPrefix(strings.TrimSpace(text), "[")
	if end := strings.IndexFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",%]", r)
	}); end >= 0 {
		text = text[:end]
	}
	if ipv4, err := netip.ParseAddrPort(text); err == nil {
		text = ipv4.Addr().String()
	}
	if net.ParseIP(text) == nil {
		return ""
	}
	return text
}
