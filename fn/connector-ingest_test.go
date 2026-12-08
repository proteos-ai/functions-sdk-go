package fn_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"go.proteos.ai/functions-sdk-go/fn"
	"go.proteos.ai/functions-sdk-go/internal/dispatch"
)

func ingestEnvelope(t *testing.T, input string) []byte {
	t.Helper()
	envelope, err := json.Marshal(map[string]any{"action": "stub-crm-ingest", "parameters": json.RawMessage(input),
		"org_id": "org-1", "source": map[string]string{"id": "u-deployer", "type": "person"}})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

// The webhook handler gets the vendor's request as it arrived (the raw body
// byte for byte, so a signature over it can be checked) and the connection
// the path named, without a token; what it returns goes back in
// connector-service's wire shape.
func TestRegisterConnectorWebhook_HandsOverTheRequestAndEncodesTheAnswer(t *testing.T) {
	dispatch.ResetForTest()
	rawBody := []byte{0x00, 0xff, '{', '"', 'i', 'd', '"', ':', '7', '}'}
	var seenContext fn.ConnectorIngestContext
	var seenRequest fn.ConnectorWebhookRequest
	fn.RegisterConnectorWebhook(func(ctx fn.ConnectorIngestContext, request fn.ConnectorWebhookRequest) (fn.ConnectorWebhookResponse, error) {
		seenContext, seenRequest = ctx, request
		return fn.ConnectorWebhookResponse{Status: 202, ContentType: "text/plain", Body: []byte("ok"), Events: []fn.ConnectorEvent{
			// No connection named: the event is ctx.Connection's.
			{RemoteEntity: "contacts", RemoteId: "7", Action: "contact.updated", IsSourceVerified: true,
				Event: json.RawMessage(`{"type":"contact.updated"}`), Entity: map[string]any{"id": "7"}},
			{ConnectionId: "conn-9", RemoteEntity: "contacts", RemoteId: "8", Action: "contact.deleted", Entity: json.RawMessage(nil)},
		}}, nil
	})

	out, err := dispatch.RunAction(ingestEnvelope(t, `{"handler":"webhook","connector_key":"stub-crm",
		"webhook_url":"https://api.example.com/connectors/v1/ingest/custom/org-1/stub-crm",
		"webhook":{"method":"POST","path":"/conn-2","query":{"challenge":["tok"]},"headers":{"X-Stub-Signature":["abc","def"]},
			"body":"`+base64.StdEncoding.EncodeToString(rawBody)+`"},
		"connection":{"id":"conn-2","connector_key":"stub-crm","scope":"org","external_account_id":"account-2","settings":{"region":"eu"}}}`))
	if err != nil {
		t.Fatalf("RunAction: %v", err)
	}
	want := `{"status":202,"content_type":"text/plain","body":"b2s=","events":[` +
		`{"remote_entity":"contacts","remote_id":"7","action":"contact.updated","is_source_verified":true,"event":{"type":"contact.updated"},"entity":{"id":"7"}},` +
		`{"connection_id":"conn-9","remote_entity":"contacts","remote_id":"8","action":"contact.deleted"}]}`
	if string(out) != want {
		t.Errorf("result =\n%s\nwant\n%s", out, want)
	}

	if seenContext.OrgId != "org-1" || seenContext.ConnectorKey != "stub-crm" ||
		seenContext.WebhookUrl != "https://api.example.com/connectors/v1/ingest/custom/org-1/stub-crm" || seenContext.Token() != "" {
		t.Errorf("context = %+v", seenContext)
	}
	if connection := seenContext.Connection; connection.Id != "conn-2" || connection.ExternalAccountId != "account-2" ||
		connection.Settings["region"] != "eu" || connection.AccessToken != "" {
		t.Errorf("ctx.Connection = %+v, want the connection the path named, without a token", connection)
	}
	if seenRequest.Method != "POST" || seenRequest.Path != "/conn-2" || string(seenRequest.Body) != string(rawBody) {
		t.Errorf("request = %+v", seenRequest)
	}
	if seenRequest.Header("x-stub-signature") != "abc" || seenRequest.Header("X-Other") != "" {
		t.Errorf("Header lookup: %q / %q", seenRequest.Header("x-stub-signature"), seenRequest.Header("X-Other"))
	}
	if seenRequest.QueryValue("challenge") != "tok" || seenRequest.QueryValue("other") != "" {
		t.Errorf("QueryValue lookup failed")
	}
}

// A vendor with one webhook per app delivers to the bare address: the path
// names no connection, so ctx.Connection is zero, and the handler names the
// vendor's account on the event for the platform to find the connection by.
func TestRegisterConnectorWebhook_AnEventNamesTheVendorsAccount(t *testing.T) {
	dispatch.ResetForTest()
	var seenContext fn.ConnectorIngestContext
	fn.RegisterConnectorWebhook(func(ctx fn.ConnectorIngestContext, _ fn.ConnectorWebhookRequest) (fn.ConnectorWebhookResponse, error) {
		seenContext = ctx
		return fn.ConnectorWebhookResponse{Events: []fn.ConnectorEvent{
			{ExternalAccountId: "account-2", RemoteEntity: "contacts", RemoteId: "7"}}}, nil
	})

	out, err := dispatch.RunAction(ingestEnvelope(t, `{"handler":"webhook","connector_key":"stub-crm","webhook":{"method":"POST","path":""}}`))
	if err != nil {
		t.Fatalf("RunAction: %v", err)
	}
	if string(out) != `{"events":[{"external_account_id":"account-2","remote_entity":"contacts","remote_id":"7"}]}` {
		t.Errorf("result = %s", out)
	}
	if seenContext.Connection.Id != "" {
		t.Errorf("ctx.Connection = %+v, want none", seenContext.Connection)
	}
}

func TestRegisterConnectorSync_GetsTheConnectionAndTheCursor(t *testing.T) {
	dispatch.ResetForTest()
	var seenContext fn.ConnectorIngestContext
	var seenCursor string
	fn.RegisterConnectorSync(func(ctx fn.ConnectorIngestContext, cursor string) (fn.ConnectorSyncResult, error) {
		seenContext, seenCursor = ctx, cursor
		return fn.ConnectorSyncResult{Cursor: "page-3", HasMore: true,
			Events: []fn.ConnectorEvent{{RemoteEntity: "contacts", RemoteId: "1", Entity: struct {
				Id string `json:"id"`
			}{"1"}}}}, nil
	})

	out, err := dispatch.RunAction(ingestEnvelope(t, `{"handler":"sync","connector_key":"stub-crm","cursor":"page-2",
		"connection":{"id":"conn-1","connector_key":"stub-crm","scope":"org","access_token":"key-1","token_expires_at":"2026-12-05T11:00:00Z"}}`))
	if err != nil {
		t.Fatalf("RunAction: %v", err)
	}
	if string(out) != `{"events":[{"remote_entity":"contacts","remote_id":"1","entity":{"id":"1"}}],"cursor":"page-3","has_more":true}` {
		t.Errorf("result = %s", out)
	}
	if seenCursor != "page-2" || seenContext.Connection.Id != "conn-1" || seenContext.Token() != "key-1" ||
		seenContext.Connection.TokenExpiresAt.IsZero() {
		t.Errorf("cursor = %q, context = %+v", seenCursor, seenContext)
	}

	// The last page: nothing to publish, nothing more.
	dispatch.ResetForTest()
	fn.RegisterConnectorSync(func(fn.ConnectorIngestContext, string) (fn.ConnectorSyncResult, error) {
		return fn.ConnectorSyncResult{Cursor: "end"}, nil
	})
	out, err = dispatch.RunAction(ingestEnvelope(t, `{"handler":"sync","connection":{"id":"conn-1"}}`))
	if err != nil || string(out) != `{"cursor":"end"}` {
		t.Errorf("result = %s, err = %v", out, err)
	}
}

func TestRegisterConnectorInstalledAndRevoked(t *testing.T) {
	for name, register := range map[string]func(func(fn.ConnectorIngestContext) error){
		"installed": fn.RegisterConnectorInstalled, "revoked": fn.RegisterConnectorRevoked,
	} {
		dispatch.ResetForTest()
		var seen fn.ConnectorIngestContext
		register(func(ctx fn.ConnectorIngestContext) error { seen = ctx; return nil })
		out, err := dispatch.RunAction(ingestEnvelope(t, `{"handler":"`+name+`","connector_key":"stub-crm","webhook_url":"https://hook",
			"connection":{"id":"conn-1","access_token":"key-1"}}`))
		if err != nil || string(out) != `{}` {
			t.Errorf("%s: result = %s, err = %v", name, out, err)
		}
		if seen.Connection.Id != "conn-1" || seen.Token() != "key-1" || seen.WebhookUrl != "https://hook" {
			t.Errorf("%s: context = %+v", name, seen)
		}

		dispatch.ResetForTest()
		refusal := errors.New("the vendor refused the webhook")
		register(func(fn.ConnectorIngestContext) error { return refusal })
		if _, err := dispatch.RunAction(ingestEnvelope(t, `{"handler":"`+name+`","connection":{"id":"conn-1"}}`)); !errors.Is(err, refusal) {
			t.Errorf("%s: err = %v, want the handler's error", name, err)
		}
	}
}

// A manifest that points a handler at the wrong action, or an input without
// what the handler works on, fails; it does not run the handler on nothing.
func TestConnectorIngest_AMisroutedOrIncompleteCallFails(t *testing.T) {
	cases := map[string]struct {
		register func(called *bool)
		input    string
		wantErr  string
	}{
		"a sync call to the webhook handler": {
			register: func(called *bool) {
				fn.RegisterConnectorWebhook(func(fn.ConnectorIngestContext, fn.ConnectorWebhookRequest) (fn.ConnectorWebhookResponse, error) {
					*called = true
					return fn.ConnectorWebhookResponse{}, nil
				})
			},
			input: `{"handler":"sync","connection":{"id":"conn-1"}}`, wantErr: `webhook handler of a connector, it was called as "sync"`},
		"a webhook call without a request": {
			register: func(called *bool) {
				fn.RegisterConnectorWebhook(func(fn.ConnectorIngestContext, fn.ConnectorWebhookRequest) (fn.ConnectorWebhookResponse, error) {
					*called = true
					return fn.ConnectorWebhookResponse{}, nil
				})
			},
			input: `{"handler":"webhook"}`, wantErr: "carries no request"},
		"a sync call without a connection": {
			register: func(called *bool) {
				fn.RegisterConnectorSync(func(fn.ConnectorIngestContext, string) (fn.ConnectorSyncResult, error) {
					*called = true
					return fn.ConnectorSyncResult{}, nil
				})
			},
			input: `{"handler":"sync"}`, wantErr: "carries no connection"},
		"a revoked call to the installed handler": {
			register: func(called *bool) {
				fn.RegisterConnectorInstalled(func(fn.ConnectorIngestContext) error { *called = true; return nil })
			},
			input: `{"handler":"revoked","connection":{"id":"conn-1"}}`, wantErr: `installed handler of a connector, it was called as "revoked"`},
		"an installed call without a connection": {
			register: func(called *bool) {
				fn.RegisterConnectorInstalled(func(fn.ConnectorIngestContext) error { *called = true; return nil })
			},
			input: `{"handler":"installed"}`, wantErr: "carries no connection"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			dispatch.ResetForTest()
			called := false
			testCase.register(&called)
			_, err := dispatch.RunAction(ingestEnvelope(t, testCase.input))
			if err == nil || !strings.Contains(err.Error(), testCase.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, testCase.wantErr)
			}
			if called {
				t.Errorf("the handler ran")
			}
		})
	}
}

// The platform would drop an event without a remote entity; the SDK says so
// where the author sees it.
func TestConnectorIngest_AnEventWithoutARemoteEntityIsAnError(t *testing.T) {
	dispatch.ResetForTest()
	fn.RegisterConnectorSync(func(fn.ConnectorIngestContext, string) (fn.ConnectorSyncResult, error) {
		return fn.ConnectorSyncResult{Events: []fn.ConnectorEvent{{RemoteEntity: "contacts", RemoteId: "1"}, {RemoteId: "2"}}}, nil
	})
	_, err := dispatch.RunAction(ingestEnvelope(t, `{"handler":"sync","connection":{"id":"conn-1"}}`))
	if err == nil || !strings.Contains(err.Error(), "connector event 1 names no RemoteEntity") {
		t.Fatalf("err = %v", err)
	}
}

func TestConnectorIngest_RegistrationTakesTheActionSlot(t *testing.T) {
	dispatch.ResetForTest()
	fn.RegisterConnectorRevoked(func(fn.ConnectorIngestContext) error { return nil })
	defer func() {
		if recover() == nil {
			t.Errorf("a second handler in the same action registered without a panic")
		}
	}()
	fn.RegisterConnectorInstalled(func(fn.ConnectorIngestContext) error { return nil })
}
