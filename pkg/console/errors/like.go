package errors

import (
	"strings"

	clierrors "github.com/pluralsh/plural-cli/pkg/utils/errors"
)

func Like(err error, msg string) bool {
	if err == nil {
		return false
	}

	errorResponse, ok := clierrors.AsErrorResponse(err)
	if !ok {
		return false
	}

	return isLike(errorResponse, msg)
}

// NotFound reports whether Console answered that the requested object doesn't exist.
func NotFound(err error) bool {
	return Like(err, "not found") || Like(err, "could not find")
}

func isLike(err *clierrors.ErrorResponse, msg string) bool {
	if err == nil || err.GqlErrors == nil {
		return false
	}
	for _, g := range *err.GqlErrors {
		if g != nil && strings.Contains(g.Message, msg) {
			return true
		}
	}

	return false
}
