package tools

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aidenappl/openbucket-api/netguard"
)

var emailPattern = regexp.MustCompile(`^[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}$`)

func ValidateEmail(email string) error {
	if !emailPattern.MatchString(email) || utf8.RuneCountInString(email) > 254 {
		return fmt.Errorf("invalid email format")
	}
	return nil
}

func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < 8 {
		return fmt.Errorf("password must be at least 8 characters")
	}
	if utf8.RuneCountInString(password) > 128 {
		return fmt.Errorf("password must be at most 128 characters")
	}
	return nil
}

// externalLookupTimeout bounds the DNS lookup in ValidateExternalURL.
const externalLookupTimeout = 5 * time.Second

// ValidateExternalURL checks that a URL is a valid HTTPS URL pointing to a
// public (non-internal) host. Use this for SSO endpoints and any other
// admin-configured outbound URLs to prevent SSRF.
//
// It fails closed: a host that doesn't resolve is refused (APL-686; it used to
// pass). Addresses are judged with netguard.Blocked, ignoring the storage
// allowlist, so these URLs must be public even when a LAN storage server is
// allowlisted. Literal IPs in any inet_aton form (decimal, octal, hex, short)
// are recognised. The outbound clients must still dial through netguard: this
// check can't stop DNS rebinding on its own.
func ValidateExternalURL(rawURL string) error {
	ctx, cancel := context.WithTimeout(context.Background(), externalLookupTimeout)
	defer cancel()
	return validateExternalURL(ctx, net.DefaultResolver, rawURL)
}

func validateExternalURL(ctx context.Context, r netguard.Resolver, rawURL string) error {
	if rawURL == "" {
		return fmt.Errorf("URL is required")
	}

	parsed, err := url.ParseRequestURI(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}

	if !strings.EqualFold(parsed.Scheme, "https") {
		return fmt.Errorf("URL must use HTTPS scheme, got %q", parsed.Scheme)
	}

	if parsed.User != nil {
		return fmt.Errorf("URL must not contain credentials")
	}

	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if host == "" {
		return fmt.Errorf("URL must include a hostname")
	}

	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return fmt.Errorf("URL must not point to internal hosts")
	}

	if ip, ok := netguard.ParseHostIP(host); ok {
		if netguard.Blocked(ip) {
			return fmt.Errorf("URL points to a private/internal IP address (%s)", ip)
		}
		return nil
	}

	ips, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return fmt.Errorf("URL host %q does not resolve", host)
	}

	for _, ip := range ips {
		if netguard.Blocked(ip) {
			return fmt.Errorf("URL resolves to a private/internal IP address (%s)", ip)
		}
	}

	return nil
}
