package fn_test

import (
	"encoding/json"
	"strings"
	"testing"

	"go.proteos.ai/functions-sdk-go/fn"
	"go.proteos.ai/functions-sdk-go/internal/dispatch"
)

type contactInboundParams struct {
	Properties struct {
		Email          *string `json:"email,omitempty"`
		Lifecyclestage *string `json:"lifecyclestage,omitempty"`
	} `json:"properties"`
}

type contactInboundResult struct {
	Email *string `json:"email,omitempty"`
	Stage *string `json:"stage,omitempty"`
}

type contactOutboundParams struct {
	Email *string `json:"email,omitempty"`
}

type contactOutboundResult struct {
	Properties struct {
		Email *string `json:"email,omitempty"`
	} `json:"properties"`
}

func mappingEnvelope(t *testing.T, input string) []byte {
	t.Helper()
	envelope, err := json.Marshal(map[string]any{"action": "hubspot-contacts-mapping", "parameters": json.RawMessage(input),
		"org_id": "org-1", "source": map[string]string{"id": "u-1", "type": "person"}})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

func registerContactMapping(seen *fn.ConnectorMappingContext, target *map[string]any) {
	fn.RegisterConnectorMapping(
		fn.InboundMapping(func(ctx fn.ConnectorMappingContext, input fn.ConnectorMappingInput[contactInboundParams]) (fn.ConnectorMappingOutput[contactInboundResult], error) {
			*seen, *target = ctx, input.Target
			if input.Source.Properties.Email == nil {
				return fn.ConnectorMappingOutput[contactInboundResult]{Skip: true}, nil
			}
			email := strings.ToLower(*input.Source.Properties.Email)
			return fn.ConnectorMappingOutput[contactInboundResult]{Values: contactInboundResult{Email: &email}}, nil
		}),
		fn.OutboundMapping(func(ctx fn.ConnectorMappingContext, input fn.ConnectorMappingInput[contactOutboundParams]) (fn.ConnectorMappingOutput[contactOutboundResult], error) {
			*seen = ctx
			var result contactOutboundResult
			result.Properties.Email = input.Source.Email
			return fn.ConnectorMappingOutput[contactOutboundResult]{Values: result}, nil
		}),
	)
}

// One action serves both directions: the input's direction picks the handler,
// the source decodes into that direction's params, and a field the handler
// leaves unset is absent from the values, so the engine does not write it.
func TestRegisterConnectorMapping_RoutesByDirection(t *testing.T) {
	dispatch.ResetForTest()
	var seen fn.ConnectorMappingContext
	var target map[string]any
	registerContactMapping(&seen, &target)

	out, err := dispatch.RunAction(mappingEnvelope(t, `{"direction":"inbound","verb":"updated","mapping_key":"hubspot-contacts",
		"remote_entity":"contacts","entity_slug":"contact","connection":{"id":"conn-1","connector_key":"hubspot"},
		"link":{"remote_id":"101","record_id":"rec-1"},"source":{"properties":{"email":"Ada@Example.com","lifecyclestage":"lead"}},
		"target":{"id":"rec-1","stage":"new"}}`))
	if err != nil {
		t.Fatalf("RunAction inbound: %v", err)
	}
	if string(out) != `{"values":{"email":"ada@example.com"}}` {
		t.Errorf("inbound result = %s", out)
	}
	want := fn.ConnectorMappingContext{Context: seen.Context, Direction: "inbound", Verb: "updated", MappingKey: "hubspot-contacts",
		RemoteEntity: "contacts", EntitySlug: "contact", ConnectionId: "conn-1", ConnectorKey: "hubspot", RemoteId: "101", RecordId: "rec-1"}
	if seen.OrgId != "org-1" || seen.Direction != want.Direction || seen.Verb != want.Verb || seen.MappingKey != want.MappingKey ||
		seen.RemoteEntity != want.RemoteEntity || seen.EntitySlug != want.EntitySlug || seen.ConnectionId != want.ConnectionId ||
		seen.ConnectorKey != want.ConnectorKey || seen.RemoteId != want.RemoteId || seen.RecordId != want.RecordId {
		t.Errorf("context = %+v", seen)
	}
	if target["stage"] != "new" {
		t.Errorf("target = %v", target)
	}

	out, err = dispatch.RunAction(mappingEnvelope(t, `{"direction":"outbound","verb":"created","source":{"email":"ada@example.com"}}`))
	if err != nil {
		t.Fatalf("RunAction outbound: %v", err)
	}
	if string(out) != `{"values":{"properties":{"email":"ada@example.com"}}}` {
		t.Errorf("outbound result = %s", out)
	}
	if seen.Direction != "outbound" || seen.RemoteId != "" {
		t.Errorf("outbound context = %+v", seen)
	}
}

func TestRegisterConnectorMapping_SkipWritesNoValues(t *testing.T) {
	dispatch.ResetForTest()
	var seen fn.ConnectorMappingContext
	var target map[string]any
	registerContactMapping(&seen, &target)

	out, err := dispatch.RunAction(mappingEnvelope(t, `{"direction":"inbound","verb":"created","source":{"properties":{}}}`))
	if err != nil {
		t.Fatalf("RunAction: %v", err)
	}
	if string(out) != `{"skip":true}` {
		t.Errorf("result = %s, want a skip without values", out)
	}
}

// A mapping that syncs one way registers one handler; an event of the other
// direction is an error, not a silent no-op.
func TestRegisterConnectorMapping_AMissingDirectionFails(t *testing.T) {
	dispatch.ResetForTest()
	fn.RegisterConnectorMapping(fn.InboundMapping(func(_ fn.ConnectorMappingContext, _ fn.ConnectorMappingInput[contactInboundParams]) (fn.ConnectorMappingOutput[contactInboundResult], error) {
		return fn.ConnectorMappingOutput[contactInboundResult]{}, nil
	}))

	_, err := dispatch.RunAction(mappingEnvelope(t, `{"direction":"outbound","verb":"created","mapping_key":"hubspot-contacts","source":{}}`))
	if err == nil || !strings.Contains(err.Error(), `no "outbound" handler`) {
		t.Fatalf("err = %v, want a missing-handler error", err)
	}
}

func TestRegisterConnectorMapping_RefusesADirectionTwiceAndNone(t *testing.T) {
	inbound := func() fn.ConnectorMappingHandler {
		return fn.InboundMapping(func(_ fn.ConnectorMappingContext, _ fn.ConnectorMappingInput[contactInboundParams]) (fn.ConnectorMappingOutput[contactInboundResult], error) {
			return fn.ConnectorMappingOutput[contactInboundResult]{}, nil
		})
	}
	for name, register := range map[string]func(){
		"twice": func() { fn.RegisterConnectorMapping(inbound(), inbound()) },
		"none":  func() { fn.RegisterConnectorMapping() },
	} {
		t.Run(name, func(t *testing.T) {
			dispatch.ResetForTest()
			defer func() {
				if recover() == nil {
					t.Fatal("expected a panic")
				}
			}()
			register()
		})
	}
}
