package fn

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"time"

	sdk "go.proteos.ai/sdk"
	"go.proteos.ai/sdk/account"
	"go.proteos.ai/sdk/agent"
	"go.proteos.ai/sdk/connectors"
	"go.proteos.ai/sdk/conversation"
	"go.proteos.ai/sdk/data"
	"go.proteos.ai/sdk/enrichment"
	"go.proteos.ai/sdk/functions"
	"go.proteos.ai/sdk/knowledge"
	"go.proteos.ai/sdk/meta"
	"go.proteos.ai/sdk/registry"
	"go.proteos.ai/sdk/scheduling"
	"go.proteos.ai/sdk/source"
	"go.proteos.ai/sdk/storage"
	"go.proteos.ai/sdk/usage"
	"go.proteos.ai/sdk/workflow"
)

// The platform clients: the Go SDK, ready to call from a handler. Each is the
// same client a service or the CLI builds with sdk.NewClient, except that its
// requests leave through the host (`//go:wasmimport fn platform_request`)
// instead of a socket. The host forwards each one as the invoking user, so a
// call succeeds exactly when that user could make it themselves.
//
//	message, err := fn.Conversation.Messages.Send(ctx, conversationapi.SendMessageRequest{...})
//	if sdk.IsNotFound(err) { ... }
//
// fn.Context is a context.Context, so a handler passes its ctx straight in.
//
// What a call returns:
//
//   - The service's own answer, decoded. A non-2xx answer is the same
//     *sdk.Error a service would see; test it with sdk.IsNotFound and friends
//     (not errors.Is(err, fn.ErrNotFound), which is for the typed fn.* calls).
//   - fn.ErrPermissionDenied when the host does not forward the call: a route
//     it refuses outright, or a service the deployment keeps closed.
//   - fn.ErrBadInput for a call that is not JSON both ways. Uploads, downloads
//     and streams (multipart and raw methods) are not available to functions.
//
// Names that are easy to confuse: fn.Connectors is the connector-service
// client, fn.Connections is the older typed surface for a connection's token
// and methods, and fn.Conversation.Connections lists messaging connections.
//
// The storage client is at fn.Storage.Files.
var (
	Account      = account.New(platformClient)
	Agent        = agent.New(platformClient)
	Connectors   = connectors.New(platformClient)
	Conversation = conversation.New(platformClient)
	Data         = data.New(platformClient)
	Enrichment   = enrichment.New(platformClient)
	Functions    = functions.New(platformClient)
	Knowledge    = knowledge.New(platformClient)
	Meta         = meta.New(platformClient)
	Registry     = registry.New(platformClient)
	Scheduling   = scheduling.New(platformClient)
	// SourceRepositories is the source-service client. fn.Source is taken by
	// the invocation's origin, so the client carries its resource's name. Its
	// GitRemote builds on the client's base URL, which a function does not have.
	SourceRepositories = source.New(platformClient)
	Usage              = usage.New(platformClient)
	Workflow           = workflow.New(platformClient)
)

// platformStorage backs fn.Storage.Files (see storage.go).
var platformStorage = storage.New(platformClient)

// platformBaseURL only gives the SDK a well-formed URL to build requests on.
// Nothing resolves it: the host picks the service from the path.
const platformBaseURL = "http://platform.invalid"

var platformClient = newPlatformClient()

func newPlatformClient() *sdk.Client {
	client, err := sdk.NewClient(sdk.WithBaseURL(platformBaseURL), sdk.WithDoer(platformDoer{}))
	if err != nil {
		// NewClient fails only without a base URL, which is the constant above.
		panic("fn: platform client: " + err.Error())
	}
	return client
}

// platformRequestEnvelope is the JSON shape the fn.platform_request host fn
// expects. Path carries the query string.
type platformRequestEnvelope struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    []byte            `json:"body,omitempty"`
	// TimeoutMs is what is left of the request's deadline; omitted means the
	// host default (30s).
	TimeoutMs int64 `json:"timeout_ms,omitempty"`
}

type platformResponseEnvelope struct {
	StatusCode int               `json:"status_code"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       []byte            `json:"body,omitempty"`
}

// platformForwardedHeaders are the request headers the host accepts from a
// guest. Identity is the host's to set, so nothing else is worth sending.
// If-Match carries the version of a conditional record update
// (fn.Data.Records.UpdateIfUnchanged). Idempotency-Key carries the key of a
// send or channel action that must happen once however often the function is
// retried (fn.Conversation.Messages.SendOnce, ChannelActions.PerformOnce).
var platformForwardedHeaders = []string{"Content-Type", "Accept", "If-Match", "Idempotency-Key"}

// platformDoer is the sdk.Doer of a guest: it hands the request the SDK built
// to the host and turns the host's answer back into an *http.Response.
type platformDoer struct{}

func (platformDoer) Do(request *http.Request) (*http.Response, error) {
	ctx := request.Context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	envelope := platformRequestEnvelope{
		Method: request.Method,
		Path:   request.URL.RequestURI(),
	}
	for _, name := range platformForwardedHeaders {
		if value := request.Header.Get(name); value != "" {
			if envelope.Headers == nil {
				envelope.Headers = map[string]string{}
			}
			envelope.Headers[name] = value
		}
	}
	if request.Body != nil {
		body, err := io.ReadAll(request.Body)
		_ = request.Body.Close()
		if err != nil {
			return nil, err
		}
		envelope.Body = body
	}
	if deadline, ok := ctx.Deadline(); ok {
		// Round up so the last fraction of a millisecond stays a short
		// timeout instead of becoming 0, which the host reads as its default.
		envelope.TimeoutMs = int64((time.Until(deadline) + time.Millisecond - 1) / time.Millisecond)
		if envelope.TimeoutMs <= 0 {
			envelope.TimeoutMs = 1
		}
	}

	requestBytes, err := json.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	dataBytes, err := callDecode(transport.platformRequest, requestBytes)
	if err != nil {
		return nil, err
	}
	var response platformResponseEnvelope
	if err := json.Unmarshal(dataBytes, &response); err != nil {
		return nil, err
	}

	header := http.Header{}
	for name, value := range response.Headers {
		header.Set(name, value)
	}
	return &http.Response{
		Status:        http.StatusText(response.StatusCode),
		StatusCode:    response.StatusCode,
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(response.Body)),
		ContentLength: int64(len(response.Body)),
		Request:       request,
	}, nil
}
