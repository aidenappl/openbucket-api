package aws

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// CreateFolder safely creates a "folder" (prefix object) in a bucket without overwriting.
func CreateFolder(ctx context.Context, bucket, folder string) error {
	s3Client, err := GetS3Client(ctx)
	if err != nil {
		return fmt.Errorf("failed to get S3 client: %w", err)
	}

	if folder == "" || folder[len(folder)-1] != '/' {
		folder += "/"
	}

	// Step 1: Check if it already exists
	_, err = s3Client.HeadObject(context.WithoutCancel(ctx), &s3.HeadObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(folder),
	})
	if err == nil {
		// It already exists
		return fmt.Errorf("folder '%s' already exists", folder)
	}

	// If it's a real error other than "NotFound", propagate it
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "NotFound" {
		return fmt.Errorf("error checking folder existence: %w", err)
	}

	// Step 2: Upload the zero-byte "folder" object
	_, err = s3Client.PutObject(context.WithoutCancel(ctx), &s3.PutObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(folder),
		Body:   bytes.NewReader([]byte{}),
	})
	if err != nil {
		return fmt.Errorf("failed to create folder: %w", err)
	}

	return nil
}
