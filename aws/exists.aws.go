package aws

import (
	"context"
	"errors"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// ErrDestinationExists is returned by RenameObject / RenameFolder when the
// destination is taken and overwriting wasn't asked for. Handlers answer 409.
//
// openbucket-go overwrites on CopyObject, as S3 does (openbucket-go#23).
// Before that a rename onto an existing name failed by accident; this keeps
// it from silently replacing someone's file — or merging two folders — now.
var ErrDestinationExists = errors.New("destination already exists")

// objectExists reports whether key exists in bucket.
func objectExists(ctx context.Context, c *s3.Client, bucket, key string) (bool, error) {
	_, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err == nil {
		return true, nil
	}
	var rf *awshttp.ResponseError
	if errors.As(err, &rf) && rf.HTTPStatusCode() == http.StatusNotFound {
		return false, nil
	}
	return false, err
}

// prefixInUse reports whether any key starts with prefix.
// listPages walks ListObjectsV2 pages like SDK v1's ListObjectsV2Pages: fn
// gets each page and whether it is the last, and returns false to stop.
func listPages(ctx context.Context, c *s3.Client, in *s3.ListObjectsV2Input, fn func(*s3.ListObjectsV2Output, bool) bool) error {
	p := s3.NewListObjectsV2Paginator(c, in)
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		if !fn(page, !p.HasMorePages()) {
			return nil
		}
	}
	return nil
}

func prefixInUse(ctx context.Context, c *s3.Client, bucket, prefix string) (bool, error) {
	out, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucket), Prefix: aws.String(prefix), MaxKeys: aws.Int32(1),
	})
	if err != nil {
		return false, err
	}
	return len(out.Contents) > 0 || len(out.CommonPrefixes) > 0, nil
}
