package aws

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// RenameObject moves sourceKey to destinationKey (copy, confirm, delete). An
// existing destination is ErrDestinationExists unless overwrite is set.
// SDK v1's WaitUntilObjectExists polled every 5s, 20 times. Keep that timing.
const objectExistsMaxWait = 100 * time.Second

func objectExistsWaiterOptions(o *s3.ObjectExistsWaiterOptions) {
	o.MinDelay = 5 * time.Second
	o.MaxDelay = 5 * time.Second
}

func RenameObject(ctx context.Context, bucket, sourceKey, destinationKey string, overwrite bool) error {
	// Reject renaming folders (by convention, keys ending in '/')
	if strings.HasSuffix(sourceKey, "/") {
		return fmt.Errorf("cannot rename a folder object: %q", sourceKey)
	}

	s3Client, err := GetS3Client(ctx)
	if err != nil {
		return fmt.Errorf("failed to get S3 client: %w", err)
	}

	if sourceKey == destinationKey {
		return nil // nothing to move; a self-copy is refused by storage anyway
	}
	if !overwrite {
		taken, err := objectExists(ctx, s3Client, bucket, destinationKey)
		if err != nil {
			return fmt.Errorf("failed to check destination: %w", err)
		}
		if taken {
			return ErrDestinationExists
		}
	}

	// Step 1: Copy the object
	_, err = s3Client.CopyObject(context.WithoutCancel(ctx), &s3.CopyObjectInput{
		Bucket:     aws.String(bucket),
		CopySource: aws.String(url.PathEscape(fmt.Sprintf("%s/%s", bucket, sourceKey))),
		Key:        aws.String(destinationKey),
	})
	if err != nil {
		return fmt.Errorf("failed to copy object: %w", err)
	}

	// Step 2: Confirm the copy succeeded
	err = s3.NewObjectExistsWaiter(s3Client, objectExistsWaiterOptions).Wait(context.WithoutCancel(ctx), &s3.HeadObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(destinationKey),
	}, objectExistsMaxWait)
	if err != nil {
		return fmt.Errorf("destination object not confirmed: %w", err)
	}

	// Step 3: Delete original object
	_, err = s3Client.DeleteObject(context.WithoutCancel(ctx), &s3.DeleteObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(sourceKey),
	})
	if err != nil {
		return fmt.Errorf("failed to delete original object: %w", err)
	}

	return nil
}
