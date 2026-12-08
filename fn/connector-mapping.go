package fn

import (
	"encoding/json"
	"fmt"

	"go.proteos.ai/functions-sdk-go/internal/dispatch"
)

// Directions of a connector mapping, as the engine names them. Inbound maps
// a remote object to the platform side, outbound the other way.
const (
	ConnectorMappingInbound  = "inbound"
	ConnectorMappingOutbound = "outbound"
)

// ConnectorMappingContext is the first argument of a connector mapping
// handler: the usual per-call identity plus what the engine knows about the
// pair it is syncing.
type ConnectorMappingContext struct {
	Context
	// Direction is ConnectorMappingInbound or ConnectorMappingOutbound.
	Direction string
	// Verb is what happened to the source object: "created" or "updated".
	// Deletions never reach a handler; the mapping's rule decides them.
	Verb string
	// MappingKey, RemoteEntity and EntitySlug identify the mapping.
	MappingKey   string
	RemoteEntity string
	EntitySlug   string
	// ConnectionId and ConnectorKey name the connection the object belongs
	// to. Call its methods with fn.Connections when the handler has to read
	// more than the source object holds.
	ConnectionId string
	ConnectorKey string
	// RemoteId and RecordId are the two sides of the link. The target's id
	// is empty while the pair is not linked yet.
	RemoteId string
	RecordId string
}

// ConnectorMappingInput is what a handler maps. Source holds the fields the
// direction declares in its `params`, read from the source object: the
// remote object inbound, the record outbound. Target is the other side as it
// is now, or nil when the pair is not linked or the target was not read.
type ConnectorMappingInput[P any] struct {
	Source P
	Target map[string]any
}

// ConnectorMappingOutput is what a handler answers. Values holds the fields
// the direction declares in its `returns`; a field left unset (nil pointer)
// is not written. Skip writes nothing for this event.
//
// A handler returns its result and never writes it itself: a record or
// remote write made inside a handler bypasses the engine's loop guard.
type ConnectorMappingOutput[R any] struct {
	Skip   bool
	Values R
}

// ConnectorMappingHandler is one direction of a connector mapping, built by
// InboundMapping or OutboundMapping.
type ConnectorMappingHandler struct {
	direction string
	run       func(ctx ConnectorMappingContext, source json.RawMessage, target map[string]any) (connectorMappingResult, error)
}

// connectorMappingInput and connectorMappingResult are the wire shapes the
// engine in connector-service sends and reads (connectorapi.
// InvokeConnectorMappingRequest / Response).
type connectorMappingInput struct {
	Direction    string `json:"direction"`
	Verb         string `json:"verb"`
	MappingKey   string `json:"mapping_key"`
	RemoteEntity string `json:"remote_entity"`
	EntitySlug   string `json:"entity_slug"`
	Connection   struct {
		Id           string `json:"id"`
		ConnectorKey string `json:"connector_key"`
	} `json:"connection"`
	Link struct {
		RemoteId string `json:"remote_id"`
		RecordId string `json:"record_id"`
	} `json:"link"`
	Source json.RawMessage `json:"source"`
	Target map[string]any  `json:"target"`
}

type connectorMappingResult struct {
	Skip   bool            `json:"skip,omitempty"`
	Values json.RawMessage `json:"values,omitempty"`
}

// InboundMapping wraps the handler that maps a remote object to the values
// the platform side gets. P and R are the types generated from the mapping's
// `inbound.params` and `inbound.returns` (gen/mappings).
func InboundMapping[P any, R any](handler func(ctx ConnectorMappingContext, input ConnectorMappingInput[P]) (ConnectorMappingOutput[R], error)) ConnectorMappingHandler {
	return connectorMappingHandler(ConnectorMappingInbound, handler)
}

// OutboundMapping wraps the handler that maps a record to the values the
// remote object gets. P and R are the types generated from the mapping's
// `outbound.params` and `outbound.returns`.
func OutboundMapping[P any, R any](handler func(ctx ConnectorMappingContext, input ConnectorMappingInput[P]) (ConnectorMappingOutput[R], error)) ConnectorMappingHandler {
	return connectorMappingHandler(ConnectorMappingOutbound, handler)
}

func connectorMappingHandler[P any, R any](direction string,
	handler func(ctx ConnectorMappingContext, input ConnectorMappingInput[P]) (ConnectorMappingOutput[R], error)) ConnectorMappingHandler {
	if handler == nil {
		panic("fn: connector mapping handler must not be nil")
	}
	return ConnectorMappingHandler{direction: direction, run: func(ctx ConnectorMappingContext, rawSource json.RawMessage, target map[string]any) (connectorMappingResult, error) {
		var source P
		if len(rawSource) > 0 {
			if err := json.Unmarshal(rawSource, &source); err != nil {
				return connectorMappingResult{}, fmt.Errorf("fn: decode the %s mapping source: %w", direction, err)
			}
		}
		output, err := handler(ctx, ConnectorMappingInput[P]{Source: source, Target: target})
		if err != nil {
			return connectorMappingResult{}, err
		}
		if output.Skip {
			return connectorMappingResult{Skip: true}, nil
		}
		values, err := json.Marshal(output.Values)
		if err != nil {
			return connectorMappingResult{}, fmt.Errorf("fn: encode the %s mapping values: %w", direction, err)
		}
		return connectorMappingResult{Values: values}, nil
	}}
}

// RegisterConnectorMapping registers the handlers of an action connector
// mapping: one per direction the mapping syncs, both served by this one
// action. The action's action.json carries scope "connector_mapping", and
// the mapping names the action in its action_slug. A direction without a
// handler fails the events of that direction, so register exactly the
// directions the mapping declares `params` and `returns` for. Call from
// init() in the action's main.go:
//
//	func init() {
//		fn.RegisterConnectorMapping(
//			fn.InboundMapping(func(ctx fn.ConnectorMappingContext, input fn.ConnectorMappingInput[mappings.HubspotContactsInboundParams]) (fn.ConnectorMappingOutput[mappings.HubspotContactsInboundResult], error) {
//				...
//			}),
//			fn.OutboundMapping(...),
//		)
//	}
//
// It shares the action slot with RegisterAction and RegisterGlobalAction.
func RegisterConnectorMapping(handlers ...ConnectorMappingHandler) {
	byDirection := map[string]ConnectorMappingHandler{}
	for _, handler := range handlers {
		if handler.run == nil {
			panic("fn: connector mapping handler was not built by InboundMapping or OutboundMapping")
		}
		if _, exists := byDirection[handler.direction]; exists {
			panic("fn: connector mapping registers the " + handler.direction + " direction twice")
		}
		byDirection[handler.direction] = handler
	}
	if len(byDirection) == 0 {
		panic("fn: a connector mapping needs a handler for at least one direction")
	}
	dispatch.RegisterAction(func(ctx dispatch.Context, _ dispatch.ActionTarget, raw json.RawMessage) ([]byte, error) {
		var input connectorMappingInput
		if err := json.Unmarshal(raw, &input); err != nil {
			return nil, fmt.Errorf("fn: decode the connector mapping input: %w", err)
		}
		handler, exists := byDirection[input.Direction]
		if !exists {
			return nil, fmt.Errorf("fn: this connector mapping has no %q handler (mapping %q)", input.Direction, input.MappingKey)
		}
		result, err := handler.run(ConnectorMappingContext{
			Context:      toPhotonCtx(ctx),
			Direction:    input.Direction,
			Verb:         input.Verb,
			MappingKey:   input.MappingKey,
			RemoteEntity: input.RemoteEntity,
			EntitySlug:   input.EntitySlug,
			ConnectionId: input.Connection.Id,
			ConnectorKey: input.Connection.ConnectorKey,
			RemoteId:     input.Link.RemoteId,
			RecordId:     input.Link.RecordId,
		}, input.Source, input.Target)
		if err != nil {
			return nil, err
		}
		return json.Marshal(result)
	})
}
