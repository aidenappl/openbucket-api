package aws

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func GetObjectHead(ctx context.Context, bucket, key string) (*s3.HeadObjectOutput, error) {
	s3Client, err := GetS3Client(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get S3 client: %w", err)
	}

	input := &s3.HeadObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	}

	result, err := s3Client.HeadObject(context.WithoutCancel(ctx), input)
	if err != nil {
		return nil, err
	}

	// Check if the object was found
	if result == nil {
		return nil, errors.New("object not found")
	}

	result.Metadata = canonicalMetadata(result.Metadata)
	return result, nil
}

// canonicalMetadata restores SDK v1's user-metadata key casing.
//
// ⚠️ v1 canonicalised x-amz-meta-* keys ("x-amz-meta-acl" -> "Acl"); v2
// returns them lowercase. openbucket-web reads head.Metadata.Acl for the ACL
// badge, copy-link and ACL editor, so lowercase keys would silently show
// every object as private.
func canonicalMetadata(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[http.CanonicalHeaderKey(k)] = v
	}
	return out
}
