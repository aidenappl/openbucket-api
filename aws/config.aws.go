package aws

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/aidenappl/openbucket-api/cache"
	"github.com/aidenappl/openbucket-api/middleware"
	"github.com/aidenappl/openbucket-api/netguard"
	"github.com/aidenappl/openbucket-api/tools"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// GetSessionFromContext extracts session claims from context.
func GetSessionFromContext(ctx context.Context) (*tools.SessionClaims, error) {
	sessionData := middleware.GetSession(ctx)
	if sessionData == nil {
		return nil, fmt.Errorf("no session found in context")
	}
	return sessionData, nil
}

// storageHTTPClient is shared by every S3 session.
//
// ⚠️ The SDK default is http.DefaultClient, which keeps 2 idle connections
// per host. The storage servers are reached through Cloudflare
// (cdn.appleby.cloud, cdn.trailblaze.to), so a 100-key bulk HEAD opened ~98
// fresh TCP+TLS connections every time, and every listing page after a quiet
// spell paid a handshake. This pool keeps them warm and negotiates HTTP/2,
// which multiplexes concurrent requests over one connection.
//
// No overall Timeout: downloads stream objects of any size.
//
// ⚠️ Session endpoints are user-supplied (APL-250, SSRF). Every dial goes
// through netguard.Control, which refuses loopback, private and link-local
// addresses that aren't allowlisted (the LAN storage mappings and
// OB_STORAGE_ALLOWED_PRIVATE). It checks the resolved IP of every connection,
// so redirects and DNS rebinding are covered too. No environment proxy: the
// dial target would be the proxy, which would bypass the check.
var storageHTTPClient = &http.Client{
	Transport: &http.Transport{
		DialContext:         netguard.Dialer(10*time.Second, 30*time.Second).DialContext,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 128,
		// At most this many connections to one storage server. ~400 at once
		// deadlocked openbucket-go's 100-connection DB pool (2026-10-15);
		// extra requests queue here instead of piling onto storage.
		MaxConnsPerHost:       48,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	},
}

// CreateAWSSession creates an AWS session from context session claims, for
// the API's own calls to storage: on the session's LAN endpoint when one is
// mapped (see internalEndpoint). It verifies that the session belongs to the
// authenticated user. Sessions are cached by session ID for 5 minutes.
func CreateAWSSession(ctx context.Context) (*s3.Client, error) {
	return createSession(ctx, false)
}

// createPublicSession is CreateAWSSession on the session's public endpoint,
// for URLs handed to clients (presigned links). Cached under the negated
// session id.
func createPublicSession(ctx context.Context) (*s3.Client, error) {
	return createSession(ctx, true)
}

// withScheme gives a scheme-less endpoint https://, which SDK v1 did
// implicitly and SDK v2 requires.
func withScheme(endpoint string) string {
	if endpoint != "" && !strings.Contains(endpoint, "://") {
		return "https://" + endpoint
	}
	return endpoint
}

func createSession(ctx context.Context, public bool) (*s3.Client, error) {
	sessionClaims, err := GetSessionFromContext(ctx)
	if err != nil {
		return nil, err
	}

	// Verify the session belongs to the authenticated user
	userID, ok := middleware.GetUserID(ctx)
	if !ok {
		return nil, fmt.Errorf("no authenticated user in context")
	}
	if sessionClaims.UserID != int64(userID) {
		return nil, fmt.Errorf("session does not belong to authenticated user")
	}

	cacheKey := sessionClaims.SessionID
	endpoint := sessionClaims.Endpoint
	if public {
		cacheKey = -cacheKey
	} else {
		endpoint = internalEndpoint(endpoint)
	}

	// Check AWS session cache
	if cached, ok := cache.GetAWSSession(cacheKey); ok {
		return cached, nil
	}

	// Without keys, credentials come from the default chain, as with SDK v1.
	cfg, err := config.LoadDefaultConfig(context.WithoutCancel(ctx),
		config.WithRegion(sessionClaims.Region),
		config.WithHTTPClient(storageHTTPClient),
	)
	if err != nil {
		return nil, err
	}
	if sessionClaims.AccessKey != nil && sessionClaims.SecretKey != nil {
		cfg.Credentials = aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(
			*sessionClaims.AccessKey,
			*sessionClaims.SecretKey,
			"",
		))
	}

	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(withScheme(endpoint))
		o.UsePathStyle = true
		// SDK v2 adds CRC checksums to every request by default; S3-compatible
		// servers can reject them. Only send them when an operation requires
		// it, which is what SDK v1 did.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})

	cache.SetAWSSession(cacheKey, client)
	return client, nil
}

// GetS3Client creates an S3 client from context.
func GetS3Client(ctx context.Context) (*s3.Client, error) {
	return CreateAWSSession(ctx)
}

// GetPublicS3Client is GetS3Client on the session's public endpoint. Use it
// for anything whose URL leaves the API (presigning) — an internal address
// would be unreachable for the client.
func GetPublicS3Client(ctx context.Context) (*s3.Client, error) {
	return createPublicSession(ctx)
}
