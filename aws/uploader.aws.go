package aws

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

type UploadRequest struct {
	Bucket    string
	Key       string
	Body      io.ReadSeeker
	Overwrite *bool // Optional: to control whether to overwrite existing objects
	// ContentType is stored on the object and served back as its Content-Type.
	// Empty leaves it to the storage backend (binary/octet-stream).
	ContentType string
}

func Upload(ctx context.Context, req UploadRequest) error {
	s3Client, err := GetS3Client(ctx)
	if err != nil {
		return fmt.Errorf("failed to get S3 client: %w", err)
	}

	input := &s3.PutObjectInput{
		Bucket: aws.String(req.Bucket),
		Key:    aws.String(req.Key),
		Body:   req.Body,
	}
	if req.ContentType != "" {
		input.ContentType = aws.String(req.ContentType)
	}

	if req.Overwrite != nil && !*req.Overwrite {
		input.IfNoneMatch = aws.String("*")
	}

	_, err = s3Client.PutObject(context.WithoutCancel(ctx), input)

	if err != nil {
		var aerr smithy.APIError
		if errors.As(err, &aerr) {
			fmt.Println("AWS Error Code:", aerr.ErrorCode())
			fmt.Println("AWS Error Message:", aerr.ErrorMessage())
		}
		return fmt.Errorf("failed to upload file: %w", err)
	}

	return nil
}
