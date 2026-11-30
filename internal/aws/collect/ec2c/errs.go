package ec2c

import (
	"errors"

	"github.com/aws/smithy-go"

	"github.com/moveinfra/costmap/internal/model"
)

// safeErr returns a short description of err that is safe to show: the API error code when there is one. The full
// message of an AWS error can contain the caller's ARN and an encoded authorisation message, so it is not passed on.
func safeErr(err error) string {
	if err == nil {
		return "unknown error"
	}
	var api smithy.APIError
	if errors.As(err, &api) && api.ErrorCode() != "" {
		return api.ErrorCode()
	}
	return "request failed"
}

// gapStatus tells a denied call from any other failure.
func gapStatus(err error) model.GapStatus {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "UnauthorizedOperation", "AccessDenied", "AccessDeniedException", "AuthFailure":
			return model.GapDenied
		}
	}
	return model.GapError
}
