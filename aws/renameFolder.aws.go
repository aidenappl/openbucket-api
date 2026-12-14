package aws

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// ErrFolderIntoItself is returned when the destination is inside the source.
var ErrFolderIntoItself = errors.New("cannot move a folder into itself")

// RenameFolder renames a folder by copying all objects under sourcePrefix to destPrefix
// and then deleting the originals. Both prefixes should end in "/".
func RenameFolder(ctx context.Context, bucket, sourcePrefix, destPrefix string) error {
	if !strings.HasSuffix(sourcePrefix, "/") || !strings.HasSuffix(destPrefix, "/") {
		return fmt.Errorf("both source and destination must be folder-like (end in '/')")
	}

	if strings.HasPrefix(destPrefix, sourcePrefix) {
		// Copying a/ into a/b/ would list its own copies while paging.
		return ErrFolderIntoItself
	}

	s3Client, err := GetS3Client(ctx)
	if err != nil {
		return fmt.Errorf("failed to get S3 client: %w", err)
	}

	// Never merge into an existing folder: same-named files would be replaced.
	taken, err := prefixInUse(ctx, s3Client, bucket, destPrefix)
	if err != nil {
		return fmt.Errorf("failed to check destination: %w", err)
	}
	if taken {
		return ErrDestinationExists
	}

	var errs []string

	// List all objects under the source prefix
	err = listPages(context.WithoutCancel(ctx), s3Client, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucket),
		Prefix: aws.String(sourcePrefix),
	}, func(page *s3.ListObjectsV2Output, lastPage bool) bool {
		for _, obj := range page.Contents {
			if obj.Key == nil {
				continue
			}
			// Derive new key
			oldKey := *obj.Key
			newKey := strings.Replace(oldKey, sourcePrefix, destPrefix, 1)

			// Copy object — URL-encode the source key for the CopySource header
			encodedSource := url.PathEscape(fmt.Sprintf("%s/%s", bucket, oldKey))
			_, err := s3Client.CopyObject(context.WithoutCancel(ctx), &s3.CopyObjectInput{
				Bucket:     aws.String(bucket),
				CopySource: aws.String(encodedSource),
				Key:        aws.String(newKey),
			})
			if err != nil {
				errs = append(errs, fmt.Sprintf("copy %s→%s: %v", oldKey, newKey, err))
				continue
			}

			// Wait for the object to exist at newKey
			err = s3.NewObjectExistsWaiter(s3Client, objectExistsWaiterOptions).Wait(context.WithoutCancel(ctx), &s3.HeadObjectInput{
				Bucket: aws.String(bucket),
				Key:    aws.String(newKey),
			}, objectExistsMaxWait)
			if err != nil {
				errs = append(errs, fmt.Sprintf("confirm %s: %v", newKey, err))
				continue
			}

			// Delete original
			_, err = s3Client.DeleteObject(context.WithoutCancel(ctx), &s3.DeleteObjectInput{
				Bucket: aws.String(bucket),
				Key:    aws.String(oldKey),
			})
			if err != nil {
				errs = append(errs, fmt.Sprintf("delete %s: %v", oldKey, err))
				continue
			}
		}
		return true
	})

	if err != nil {
		return fmt.Errorf("failed to rename folder: %w", err)
	}
	if len(errs) > 0 {
		return fmt.Errorf("rename folder completed with %d errors: %s", len(errs), strings.Join(errs, "; "))
	}

	return nil
}
