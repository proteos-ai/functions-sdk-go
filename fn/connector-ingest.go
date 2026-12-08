package fn

import (
	"encoding/json"
	"fmt"
	"strings"

	"go.proteos.ai/functions-sdk-go/internal/dispatch"
)

// The ingest handlers of a custom connector, as connector-service names them.
const (
	connectorIngestWebhook   = "webhook"
	connectorIngestSync      = "sync"
	connectorIngestInstalled = "installed"
	connectorIngestRevoked   = "revoked"
)

// ConnectorIngestContext is the first argument of every ingest handler of a
// custom connector: the usual per-call identity plus what connector-service
// knows about the call. A vendor's webhook and a sync tick bring nobody's
// token: the webhook handler runs as the user who deployed the connector,
// and so do the others unless their connection names who it acts as.
type ConnectorIngestContext struct {
	Context
	// ConnectorKey is the connector the handler belongs to.
	ConnectorKey string
	// WebhookUrl is the connector's public webhook address in this org; what
	// a vendor appends to it reaches the webhook handler as the request's
	// Path. An installed handler registers it with the vendor (append the
	// connection's id when the vendor takes one webhook per account). Empty
	// in an environment without a public address.
	WebhookUrl string
	// Connection is the connection the call is for. For sync, installed and
	// revoked it carries its usable token. For a webhook it is the connection
	// the first segment of the request's path names (the installed handler
	// registered <WebhookUrl>/<connection id>), without a token. It is zero
	// when that segment names no active connection of this connector: the
	// connection is gone, or the vendor has one webhook per app (see
	// ConnectorEvent.ExternalAccountId).
	Connection Connection
}

// Token returns the connection's pre-resolved access token (sugar over
// ConnectorIngestContext.Connection.AccessToken). Empty in a webhook handler.
func (ctx ConnectorIngestContext) Token() string {
	return ctx.Connection.AccessToken
}

// ConnectorWebhookRequest is the vendor's HTTP request as it arrived. Nobody
// authenticated it: the handler does, by checking the vendor's signature over
// Body with a secret it reads through fn.Secrets, or by treating the payload
// as a hint and fetching the object again with the connection's token
// (fn.Connections.InvokeMethod).
type ConnectorWebhookRequest struct {
	Method string
	// Path is what the vendor appended to the connector's webhook address,
	// with its leading slash ("/<connection id>" for a connector that
	// registers one webhook per connection); empty when nothing was.
	Path    string
	Query   map[string][]string
	Headers map[string][]string
	// Body is the raw request body, byte for byte, at most 1 MB.
	Body []byte
}

// Header returns the first value of a request header, whatever its case.
func (request ConnectorWebhookRequest) Header(name string) string {
	for key, values := range request.Headers {
		if strings.EqualFold(key, name) && len(values) > 0 {
			return values[0]
		}
	}
	return ""
}

// QueryValue returns the first value of a query parameter.
func (request ConnectorWebhookRequest) QueryValue(name string) string {
	if values := request.Query[name]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// ConnectorEvent is one thing an ingest handler observed in the connected
// system. The platform publishes it as connector_event.received, the event
// connector mappings and connector triggers consume. A handler returns its
// events; it cannot publish them itself.
type ConnectorEvent struct {
	// ConnectionId and ExternalAccountId say which connection a webhook
	// handler's event belongs to. Leave both empty for the connection the
	// request's path named (ctx.Connection). For a vendor with one webhook
	// per app, set ExternalAccountId to the vendor's account id from the
	// delivery: the platform finds the connection of that account. An oauth
	// connection has its account id from the connector's identity_probe; an
	// api_key, basic or bot_token connection has the external_account_id it
	// was created or updated with, and none otherwise.
	// ConnectionId, when set, wins. An event that names no active connection
	// of this connector is dropped. A sync handler's events are its
	// connection's, whatever they name.
	ConnectionId      string
	ExternalAccountId string
	// RemoteEntity and RemoteId name the object in the connected system's
	// own words ("contacts", "7"). RemoteEntity is required.
	RemoteEntity string
	RemoteId     string
	// Action is what happened, again in the vendor's words
	// ("contact.created"). The connector's remote_entities declaration maps
	// it to created, updated or deleted. Empty for a sync find, which counts
	// as updated.
	Action string
	// IsSourceVerified says the webhook handler checked that the vendor sent
	// the request. A sync event counts as verified whatever this says.
	IsSourceVerified bool
	// Event is the vendor's notification as it came; Entity is the object's
	// current state. Both are any JSON-marshallable value (json.RawMessage
	// passes through untouched). A deletion carries no Entity.
	Event  any
	Entity any
}

// ConnectorWebhookResponse is what a webhook handler answers: what the vendor
// is told and the events to publish. The vendor is answered only once every
// event is published; when that fails it is answered 503, so it delivers
// again.
type ConnectorWebhookResponse struct {
	// Status is the HTTP status for the vendor; 0 means 200. A redirect or
	// anything outside 200-599 is refused. A request the handler does not
	// trust is answered with a 401 and no events, not with an error: an
	// error tells the vendor the platform failed.
	Status int
	// ContentType and Body answer vendors that expect something back (a
	// verification challenge echoed, for instance). No other header can be
	// set.
	ContentType string
	Body        []byte
	Events      []ConnectorEvent
}

// ConnectorSyncResult is one page a sync handler read. The platform
// publishes Events and only then stores Cursor, so a page whose publish
// fails is asked for again with the cursor it was asked for with: make
// reading a page repeatable.
type ConnectorSyncResult struct {
	Events []ConnectorEvent
	// Cursor is handed back on the next call, unread by the platform.
	Cursor string
	// HasMore asks for the next call a minute later, without waiting for the
	// connector's sync period. It is honoured only while the cursor moves or
	// events come back.
	HasMore bool
}

// The wire shapes connector-service sends and reads
// (connectorapi.InvokeConnectorIngestRequest / Response).
type connectorIngestInput struct {
	Handler      string `json:"handler"`
	ConnectorKey string `json:"connector_key"`
	WebhookUrl   string `json:"webhook_url"`
	Webhook      *struct {
		Method  string              `json:"method"`
		Path    string              `json:"path"`
		Query   map[string][]string `json:"query"`
		Headers map[string][]string `json:"headers"`
		Body    []byte              `json:"body"`
	} `json:"webhook"`
	Connection *dispatch.ConnectionInfo `json:"connection"`
	Cursor     string                   `json:"cursor"`
}

type connectorIngestEvent struct {
	ConnectionId      string          `json:"connection_id,omitempty"`
	ExternalAccountId string          `json:"external_account_id,omitempty"`
	RemoteEntity      string          `json:"remote_entity"`
	RemoteId          string          `json:"remote_id"`
	Action            string          `json:"action,omitempty"`
	IsSourceVerified  bool            `json:"is_source_verified,omitempty"`
	Event             json.RawMessage `json:"event,omitempty"`
	Entity            json.RawMessage `json:"entity,omitempty"`
}

type connectorIngestOutput struct {
	Status      int                    `json:"status,omitempty"`
	ContentType string                 `json:"content_type,omitempty"`
	Body        []byte                 `json:"body,omitempty"`
	Events      []connectorIngestEvent `json:"events,omitempty"`
	Cursor      string                 `json:"cursor,omitempty"`
	HasMore     bool                   `json:"has_more,omitempty"`
}

// RegisterConnectorWebhook registers the webhook handler of a custom
// connector: the code in connectors/<key>/ingest/webhook/main.go. The
// platform calls it for every request to the connector's webhook address.
// Call from init():
//
//	func init() {
//		fn.RegisterConnectorWebhook(func(ctx fn.ConnectorIngestContext, request fn.ConnectorWebhookRequest) (fn.ConnectorWebhookResponse, error) {
//			secret, err := fn.Secrets.Read(ctx.Context, "ACME_WEBHOOK_SECRET")
//			...
//			// The event is ctx.Connection's, the connection the path named.
//			return fn.ConnectorWebhookResponse{Events: []fn.ConnectorEvent{{
//				RemoteEntity: "contacts", RemoteId: id,
//				Action: "contact.updated", IsSourceVerified: true, Entity: contact,
//			}}}, nil
//		})
//	}
//
// An ingest handler takes the action slot, like RegisterAction.
func RegisterConnectorWebhook(handler func(ctx ConnectorIngestContext, request ConnectorWebhookRequest) (ConnectorWebhookResponse, error)) {
	if handler == nil {
		panic("fn: connector webhook handler must not be nil")
	}
	registerConnectorIngest(connectorIngestWebhook, func(ctx ConnectorIngestContext, input connectorIngestInput) (connectorIngestOutput, error) {
		if input.Webhook == nil {
			return connectorIngestOutput{}, fmt.Errorf("fn: the connector webhook input carries no request")
		}
		request := ConnectorWebhookRequest{Method: input.Webhook.Method, Path: input.Webhook.Path, Query: input.Webhook.Query,
			Headers: input.Webhook.Headers, Body: input.Webhook.Body}
		response, err := handler(ctx, request)
		if err != nil {
			return connectorIngestOutput{}, err
		}
		events, err := encodeConnectorEvents(response.Events)
		if err != nil {
			return connectorIngestOutput{}, err
		}
		return connectorIngestOutput{Status: response.Status, ContentType: response.ContentType, Body: response.Body, Events: events}, nil
	})
}

// RegisterConnectorSync registers the sync handler of a custom connector:
// the code in connectors/<key>/ingest/sync/main.go. The platform calls it
// for each active connection once per sync period (connector.json,
// ingest.sync_period_minutes), one page per call, with the cursor the last
// call returned (empty on the first). A call has one minute.
func RegisterConnectorSync(handler func(ctx ConnectorIngestContext, cursor string) (ConnectorSyncResult, error)) {
	if handler == nil {
		panic("fn: connector sync handler must not be nil")
	}
	registerConnectorIngest(connectorIngestSync, func(ctx ConnectorIngestContext, input connectorIngestInput) (connectorIngestOutput, error) {
		if input.Connection == nil {
			return connectorIngestOutput{}, fmt.Errorf("fn: the connector sync input carries no connection")
		}
		result, err := handler(ctx, input.Cursor)
		if err != nil {
			return connectorIngestOutput{}, err
		}
		events, err := encodeConnectorEvents(result.Events)
		if err != nil {
			return connectorIngestOutput{}, err
		}
		return connectorIngestOutput{Events: events, Cursor: result.Cursor, HasMore: result.HasMore}, nil
	})
}

// RegisterConnectorInstalled registers the handler the platform calls when a
// connection of a custom connector becomes active
// (connectors/<key>/ingest/installed/main.go): register the vendor's webhook
// at ctx.WebhookUrl, for instance. An error sets the connection to error
// with the message as its status detail.
func RegisterConnectorInstalled(handler func(ctx ConnectorIngestContext) error) {
	registerConnectorLifecycle(connectorIngestInstalled, handler)
}

// RegisterConnectorRevoked registers the handler the platform calls before a
// connection of a custom connector is deleted
// (connectors/<key>/ingest/revoked/main.go): remove the vendor's webhook,
// for instance. Best effort: the connection is deleted whatever it returns.
func RegisterConnectorRevoked(handler func(ctx ConnectorIngestContext) error) {
	registerConnectorLifecycle(connectorIngestRevoked, handler)
}

func registerConnectorLifecycle(name string, handler func(ctx ConnectorIngestContext) error) {
	if handler == nil {
		panic("fn: connector " + name + " handler must not be nil")
	}
	registerConnectorIngest(name, func(ctx ConnectorIngestContext, input connectorIngestInput) (connectorIngestOutput, error) {
		if input.Connection == nil {
			return connectorIngestOutput{}, fmt.Errorf("fn: the connector %s input carries no connection", name)
		}
		return connectorIngestOutput{}, handler(ctx)
	})
}

// registerConnectorIngest puts one ingest handler into the action slot. The
// input names the handler it is meant for; a manifest that points a handler
// at the wrong action fails loudly.
func registerConnectorIngest(name string, run func(ctx ConnectorIngestContext, input connectorIngestInput) (connectorIngestOutput, error)) {
	dispatch.RegisterAction(func(ctx dispatch.Context, _ dispatch.ActionTarget, raw json.RawMessage) ([]byte, error) {
		var input connectorIngestInput
		if err := json.Unmarshal(raw, &input); err != nil {
			return nil, fmt.Errorf("fn: decode the connector ingest input: %w", err)
		}
		if input.Handler != name {
			return nil, fmt.Errorf("fn: this is the %s handler of a connector, it was called as %q", name, input.Handler)
		}
		ingestContext := ConnectorIngestContext{Context: toPhotonCtx(ctx), ConnectorKey: input.ConnectorKey, WebhookUrl: input.WebhookUrl}
		if input.Connection != nil {
			ingestContext.Connection = toConnection(*input.Connection)
		}
		output, err := run(ingestContext, input)
		if err != nil {
			return nil, err
		}
		return json.Marshal(output)
	})
}

func encodeConnectorEvents(events []ConnectorEvent) ([]connectorIngestEvent, error) {
	encoded := make([]connectorIngestEvent, 0, len(events))
	for index, event := range events {
		if event.RemoteEntity == "" {
			return nil, fmt.Errorf("fn: connector event %d names no RemoteEntity", index)
		}
		notification, err := encodeConnectorEventPart(event.Event)
		if err != nil {
			return nil, fmt.Errorf("fn: encode the Event of connector event %d: %w", index, err)
		}
		entity, err := encodeConnectorEventPart(event.Entity)
		if err != nil {
			return nil, fmt.Errorf("fn: encode the Entity of connector event %d: %w", index, err)
		}
		encoded = append(encoded, connectorIngestEvent{ConnectionId: event.ConnectionId, ExternalAccountId: event.ExternalAccountId,
			RemoteEntity: event.RemoteEntity, RemoteId: event.RemoteId, Action: event.Action, IsSourceVerified: event.IsSourceVerified, Event: notification, Entity: entity})
	}
	return encoded, nil
}

// encodeConnectorEventPart marshals an event's Event or Entity; nothing (nil,
// an empty raw message, a JSON null) stays absent, which is how a deletion
// says it has no entity.
func encodeConnectorEventPart(value any) (json.RawMessage, error) {
	if value == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(encoded) == 0 || string(encoded) == "null" {
		return nil, nil
	}
	return encoded, nil
}
