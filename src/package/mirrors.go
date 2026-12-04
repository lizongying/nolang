package pkg

import (
	"net/url"
	"strings"
)

// MirrorURLs returns the ordered list of URLs to try for a GitHub release
// asset: each configured mirror first (in the given priority order), then the
// original URL as the final fallback.
//
// Mirrors use the "prefix" convention shared by the common GitHub proxies:
//
//	https://gh-proxy.com/https://github.com/owner/repo/releases/download/...
//
// i.e. the full origin URL is appended to the mirror base. This works for
// bare-host entries too (gh.llkk.cc -> https://gh.llkk.cc/https://github.com/...).
// Only https://github.com assets are mirrored; local registry URLs (used by
// tests) and any other host go straight to the origin.
//
// normalizeMirror drops malformed entries (e.g. "shturl." with no real domain)
// and adds a scheme to bare hosts, so callers can pass the list verbatim from
// NOLANG_MIRRORS.
func MirrorURLs(assetURL string, mirrors []string) []string {
	out := make([]string, 0, len(mirrors)+1)
	seen := map[string]bool{assetURL: true}
	if strings.HasPrefix(assetURL, "https://github.com/") {
		for _, m := range mirrors {
			base := normalizeMirror(m)
			if base == "" {
				continue
			}
			u := base + "/" + assetURL
			if !seen[u] {
				seen[u] = true
				out = append(out, u)
			}
		}
	}
	out = append(out, assetURL)
	return out
}

// normalizeMirror canonicalizes one mirror entry into a scheme-qualified base
// URL with no trailing slash. It returns "" for entries that cannot name a
// host (empty, or a bare label without a dot such as the truncated "shturl.").
func normalizeMirror(m string) string {
	m = strings.TrimSpace(m)
	if m == "" {
		return ""
	}
	if !strings.Contains(m, "://") {
		m = "https://" + m
	}
	m = strings.TrimRight(m, "/")
	// Strip scheme to inspect the host portion.
	host := m
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	// A trailing dot with nothing after it (e.g. "shturl.") is a truncated
	// entry, not a valid FQDN — reject it. Single-label hosts (m1, localhost)
	// are kept; they are valid in local/test setups.
	if strings.HasSuffix(host, ".") {
		return ""
	}
	return m
}

// isGitHubHost reports whether u points at GitHub itself (not a mirror).
// The Authorization bearer token must only ever be sent to GitHub — sending it
// to a third-party proxy would leak the user's GITHUB_TOKEN.
func isGitHubHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "github.com" || h == "api.github.com" || strings.HasSuffix(h, ".github.com")
}
