package aws

import (
	"errors"
	"net/http"
	"strings"

	"github.com/aidenappl/openbucket-api/responder"
	"github.com/aws/smithy-go"
)

func CheckError(err error, w http.ResponseWriter, r *http.Request) bool {
	if err == nil {
		return false
	}
	var awsErr smithy.APIError
	if errors.As(err, &awsErr) {
		switch awsErr.ErrorCode() {
		case "AccessDenied", "InvalidAccessKeyId", "SignatureDoesNotMatch", "Forbidden":
			responder.SendError(w, http.StatusForbidden, "Access denied", err)
			return true
		case "NoSuchBucket", "NoSuchKey", "NotFound":
			responder.SendError(w, http.StatusNotFound, "Resource not found", err)
			return true
		default:
			responder.SendError(w, http.StatusInternalServerError, "AWS error", err)
			return true
		}
	}
	// SDK v1's "RequestError": the request never got an answer from storage
	// (dial, TLS, timeout). SDK v2 reports those as an operation error that
	// carries no API error code.
	var opErr *smithy.OperationError
	if errors.As(err, &opErr) {
		if strings.Contains(err.Error(), "connect: connection refused") {
			responder.SendError(w, http.StatusServiceUnavailable, "Service unavailable", err)
			return true
		}
		responder.SendError(w, http.StatusBadRequest, "Bad request", err)
		return true
	}
	responder.SendError(w, http.StatusInternalServerError, "Unknown error", err)
	return true
}
