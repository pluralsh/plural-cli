package errors

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	gqlclient "github.com/Yamashou/gqlgenc/clientv2"
	consoleclient "github.com/gqlgo/gqlgenc/clientv2"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

type graphQLError struct {
	err     error
	message string
}

func (e *graphQLError) Error() string { return e.message }
func (e *graphQLError) Unwrap() error { return e.err }

// ErrorResponse is the part of a GraphQL client's error response these helpers read. The plural API client
// (Yamashou/gqlgenc) and the console client (gqlgo/gqlgenc) each have their own ErrorResponse type.
type ErrorResponse struct {
	GqlErrors      *gqlerror.List
	NetworkCode    int
	NetworkMessage string
	HasNetwork     bool
	text           string
}

// AsErrorResponse finds either client library's ErrorResponse in err's chain.
func AsErrorResponse(err error) (*ErrorResponse, bool) {
	if response := new(consoleclient.ErrorResponse); errors.As(err, &response) && response != nil {
		out := &ErrorResponse{GqlErrors: response.GqlErrors, text: response.Error()}
		if response.NetworkError != nil {
			out.HasNetwork, out.NetworkCode, out.NetworkMessage = true, response.NetworkError.Code, response.NetworkError.Message
		}
		return out, true
	}
	if response := new(gqlclient.ErrorResponse); errors.As(err, &response) && response != nil {
		out := &ErrorResponse{GqlErrors: response.GqlErrors, text: response.Error()}
		if response.NetworkError != nil {
			out.HasNetwork, out.NetworkCode, out.NetworkMessage = true, response.NetworkError.Code, response.NetworkError.Message
		}
		return out, true
	}
	return nil, false
}

// GraphQL presents server error messages while retaining the response for errors.As.
// Errors without a usable message are returned unchanged.
func GraphQL(err error) error {
	var formatted *graphQLError
	if errors.As(err, &formatted) {
		return err
	}

	response, ok := AsErrorResponse(err)
	if !ok {
		return err
	}

	var messages []string
	if response.GqlErrors != nil {
		for _, gqlErr := range *response.GqlErrors {
			if gqlErr != nil && strings.TrimSpace(gqlErr.Message) != "" {
				messages = append(messages, gqlErr.Message)
			}
		}
	}

	// Non-2xx responses can contain the same GraphQL errors in the raw HTTP
	// body. Prefer the parsed messages and avoid printing that body again.
	if len(messages) == 0 && response.HasNetwork {
		if code := response.NetworkCode; code != 0 {
			messages = append(messages, strings.TrimSpace(fmt.Sprintf("HTTP %d %s", code, http.StatusText(code))))
		} else if message := strings.TrimSpace(response.NetworkMessage); message != "" {
			messages = append(messages, message)
		}
	}
	if len(messages) == 0 {
		return err
	}

	return &graphQLError{
		err:     err,
		message: strings.Replace(err.Error(), response.text, strings.Join(messages, "; "), 1),
	}
}

// GraphQLInterceptor formats the plural API client's errors after all other request interceptors finish.
func GraphQLInterceptor(ctx context.Context, req *http.Request, info *gqlclient.GQLRequestInfo, res any, next gqlclient.RequestInterceptorFunc) error {
	return GraphQL(next(ctx, req, info, res))
}

// ConsoleGraphQLInterceptor formats the console client's errors after all other request interceptors finish.
func ConsoleGraphQLInterceptor(ctx context.Context, req *http.Request, info *consoleclient.GQLRequestInfo, res any, next consoleclient.RequestInterceptorFunc) error {
	return GraphQL(next(ctx, req, info, res))
}
