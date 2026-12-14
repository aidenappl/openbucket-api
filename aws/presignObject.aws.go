package aws

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func PresignObject(ctx context.Context, bucket, key string, expiration int64) (string, error) {
	// Public endpoint: the URL goes to the client.
	s3Client, err := GetPublicS3Client(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to get S3 client: %w", err)
	}

	if expiration <= 0 {
		expiration = 3600 // Default to 1 hour if not specified or invalid
	}

	req, err := s3.NewPresignClient(s3Client).PresignGetObject(context.WithoutCancel(ctx), &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	}, s3.WithPresignExpires(time.Duration(expiration)*time.Second))

	// Generate a presigned URL valid for the specified expiration time
	if err != nil {
		return "", fmt.Errorf("failed to sign request: %w", err)
	}

	return req.URL, nil
}
