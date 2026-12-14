package aws

import "testing"

func TestCanonicalMetadata(t *testing.T) {
	got := canonicalMetadata(map[string]string{"acl": "public-read", "content-owner": "x"})
	if got["Acl"] != "public-read" || got["Content-Owner"] != "x" || len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	if canonicalMetadata(nil) != nil {
		t.Fatal("nil must stay nil")
	}
}
