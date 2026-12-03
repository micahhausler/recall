package store

import (
	"errors"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// IsDenied reports a 403 or AccessDenied from S3; a failure to get
// credentials, such as an AssumeRole 403, isn't one.
func IsDenied(err error) bool {
	if err == nil || CredsFailure(err) || Safe(err, "") != err {
		return false
	}
	var ae smithy.APIError
	if errors.As(err, &ae) && (ae.ErrorCode() == "AccessDenied" || ae.ErrorCode() == "Forbidden") {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "AccessDenied") || strings.Contains(msg, "StatusCode: 403") || strings.Contains(msg, "Forbidden")
}

// IsNotFound reports a 404, NotFound, or NoSuchBucket.
func IsNotFound(err error) bool {
	if err == nil {
		return false
	}
	var nf *types.NotFound
	var nb *types.NoSuchBucket
	if errors.As(err, &nf) || errors.As(err, &nb) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "StatusCode: 404") || strings.Contains(msg, "NotFound") || strings.Contains(msg, "NoSuchBucket")
}
