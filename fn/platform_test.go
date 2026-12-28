package fn

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	conversationmodel "go.proteos.ai/model/conversation"
	conversationapi "go.proteos.ai/model/conversation/api"
	datamodel "go.proteos.ai/model/data"
	sdk "go.proteos.ai/sdk"
	"go.proteos.ai/sdk/conversation"
)

// capturePlatform wires a fake fn.platform_request that records every request
// envelope and answers each with the same status and JSON body.
func capturePlatform(t *testing.T, statusCode int, body string) *[]platformRequestEnvelope {
	t.Helper()
	resetTransport()
	t.Cleanup(resetTransport)
	var sent []platformRequestEnvelope
	transport.platformRequest = func(in []byte) ([]byte, error) {
		var envelope platformRequestEnvelope
		if err := json.Unmarshal(in, &envelope); err != nil {
			t.Fatalf("decode request envelope: %v", err)
		}
		sent = append(sent, envelope)
		return okEnvelope(t, platformResponseEnvelope{
			StatusCode: statusCode,
			Headers:    map[string]string{"Content-Type": "application/json"},
			Body:       []byte(body),
		}), nil
	}
	return &sent
}

func TestPlatform_Send_BuildsHostEnvelopeAndDecodesAnswer(t *testing.T) {
	sent := capturePlatform(t, 200, `{"id":"msg-1","conversation_id":"conv-1"}`)

	message, err := Conversation.Messages.Send(Context{OrgId: "org-1"}, conversationapi.SendMessageRequest{
		ConnectionId: "conn-1",
		Subject:      "Hello",
		To:           []conversationmodel.Recipient{{}},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if message.Id != "msg-1" || message.ConversationId != "conv-1" {
		t.Errorf("message = %+v", message)
	}

	if len(*sent) != 1 {
		t.Fatalf("host calls = %d, want 1", len(*sent))
	}
	envelope := (*sent)[0]
	if envelope.Method != "POST" || envelope.Path != "/conversations/v1/messages/send" {
		t.Errorf("request = %s %s", envelope.Method, envelope.Path)
	}
	wantHeaders := map[string]string{"Content-Type": "application/json", "Accept": "application/json"}
	if len(envelope.Headers) != len(wantHeaders) {
		t.Errorf("headers = %v, want exactly %v", envelope.Headers, wantHeaders)
	}
	for name, want := range wantHeaders {
		if envelope.Headers[name] != want {
			t.Errorf("header %s = %q, want %q", name, envelope.Headers[name], want)
		}
	}
	var body conversationapi.SendMessageRequest
	if err := json.Unmarshal(envelope.Body, &body); err != nil {
		t.Fatalf("decode forwarded body: %v", err)
	}
	if body.ConnectionId != "conn-1" || body.Subject != "Hello" || len(body.To) != 1 {
		t.Errorf("forwarded body = %+v", body)
	}
	// The SDK's own 30s default is the only deadline here.
	if envelope.TimeoutMs <= 29_000 || envelope.TimeoutMs > 30_000 {
		t.Errorf("timeout_ms = %d, want just under the SDK default of 30000", envelope.TimeoutMs)
	}
}

func TestPlatform_QueryStringTravelsInPath(t *testing.T) {
	sent := capturePlatform(t, 200, `{"data":[],"total":0}`)

	_, err := Conversation.Conversations.ListPage(Context{}, &conversation.ListConversationsOptions{
		ListOptions: conversation.ListOptions{Page: 2, PageSize: 25},
		Channel:     "email",
		ContactId:   "contact 1",
	})
	if err != nil {
		t.Fatalf("ListPage: %v", err)
	}
	envelope := (*sent)[0]
	if envelope.Method != "GET" {
		t.Errorf("method = %s", envelope.Method)
	}
	const want = "/conversations/v1/conversations?channel=email&contact_id=contact+1&page=2&page_size=25"
	if envelope.Path != want {
		t.Errorf("path = %q, want %q", envelope.Path, want)
	}
	if len(envelope.Body) != 0 {
		t.Errorf("GET carried a body: %q", envelope.Body)
	}
	if _, hasContentType := envelope.Headers["Content-Type"]; hasContentType {
		t.Errorf("GET without a body sent Content-Type")
	}
}

func TestPlatform_ServiceErrorIsSdkError(t *testing.T) {
	capturePlatform(t, 404, `{"code":"message_not_found","message":"no such message"}`)

	_, err := Conversation.Messages.Get(Context{}, "msg-404")
	if !sdk.IsNotFound(err) {
		t.Fatalf("err = %v, want an *sdk.Error with HTTP 404", err)
	}
	var sdkError *sdk.Error
	if !errors.As(err, &sdkError) || sdkError.Code != "message_not_found" || sdkError.Message != "no such message" {
		t.Errorf("sdk error = %+v", sdkError)
	}
}

func TestPlatform_HostRefusalIsPermissionDenied(t *testing.T) {
	resetTransport()
	t.Cleanup(resetTransport)
	transport.platformRequest = func([]byte) ([]byte, error) {
		return errEnvelope(t, "permission_denied", "POST /accounts/v1/api-keys is not available to functions"), nil
	}

	_, err := Conversation.Messages.Get(Context{}, "msg-1")
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("err = %v, want ErrPermissionDenied", err)
	}
	if sdk.IsProteosError(err) {
		t.Errorf("a call the host never forwarded reads as a service answer: %v", err)
	}
}

func TestPlatform_HostBuild_StubFailsLoudly(t *testing.T) {
	resetTransport()
	_, err := Conversation.Messages.Get(Context{}, "msg-1")
	if !errors.Is(err, errHostStubNotWired) {
		t.Errorf("err = %v, want errHostStubNotWired", err)
	}
}

func TestPlatform_DeadlineOfTheContextBoundsTheCall(t *testing.T) {
	sent := capturePlatform(t, 200, `{"id":"msg-1"}`)

	short, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Conversation.Messages.Get(Context{Ctx: short}, "msg-1"); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got := (*sent)[0].TimeoutMs; got <= 4_000 || got > 5_000 {
		t.Errorf("timeout_ms = %d, want just under 5000", got)
	}

	cancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	_, err := Conversation.Messages.Get(Context{Ctx: cancelled}, "msg-1")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if len(*sent) != 1 {
		t.Errorf("a cancelled call reached the host (%d calls)", len(*sent))
	}
}

func TestPlatform_StorageFilesSharesTheTransport(t *testing.T) {
	sent := capturePlatform(t, 200, `{"data":{"id":"file-1"}}`)

	file, err := Storage.Files.Get(Context{}, "file-1")
	if err != nil {
		t.Fatalf("Files.Get: %v", err)
	}
	if file.Id != "file-1" {
		t.Errorf("file = %+v", file)
	}
	if got := (*sent)[0].Path; got != "/storage/v1/files/file-1" {
		t.Errorf("path = %q", got)
	}
}

func TestContext_IsAContextContext(t *testing.T) {
	var zero context.Context = Context{}
	if _, hasDeadline := zero.Deadline(); hasDeadline {
		t.Errorf("zero Context has a deadline")
	}
	if zero.Done() != nil || zero.Err() != nil || zero.Value("key") != nil {
		t.Errorf("zero Context does not behave like context.Background()")
	}

	type keyType struct{}
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), keyType{}, "value"))
	var wrapped context.Context = Context{Ctx: parent}
	if wrapped.Value(keyType{}) != "value" {
		t.Errorf("Value does not reach Ctx")
	}
	cancel()
	select {
	case <-wrapped.Done():
	default:
		t.Errorf("Done is not closed after Ctx is cancelled")
	}
	if !errors.Is(wrapped.Err(), context.Canceled) {
		t.Errorf("Err = %v, want context.Canceled", wrapped.Err())
	}
}

// A conditional record update names its version in If-Match; the guest must
// hand that header to the host, or the write would silently be unconditional.
func TestPlatform_UpdateIfUnchanged_SendsIfMatchToTheHost(t *testing.T) {
	sent := capturePlatform(t, 200, `{"id":"t1","claimed_by":"ava"}`)
	read := datamodel.Record{"id": "t1", "updated_at": "2026-12-25T10:04:11.482913Z"}

	if _, err := Data.Records.UpdateIfUnchanged(Context{OrgId: "org-1"}, "task", read, datamodel.Record{"claimed_by": "ava"}); err != nil {
		t.Fatalf("UpdateIfUnchanged: %v", err)
	}

	if len(*sent) != 1 {
		t.Fatalf("host calls = %d, want 1", len(*sent))
	}
	envelope := (*sent)[0]
	if envelope.Method != "PATCH" || envelope.Path != "/data/v1/records/task/t1" {
		t.Errorf("request = %s %s", envelope.Method, envelope.Path)
	}
	if got := envelope.Headers["If-Match"]; got != `W/"2026-12-25T10:04:11.482913Z"` {
		t.Errorf("If-Match = %q", got)
	}
}

// A send that must go out once names its key in Idempotency-Key; the guest
// must hand that header to the host, or a retried function would send twice.
func TestPlatform_SendOnce_SendsIdempotencyKeyToTheHost(t *testing.T) {
	sent := capturePlatform(t, 200, `{"id":"msg-1","status":"sent"}`)

	message, err := Conversation.Messages.SendOnce(Context{OrgId: "org-1"}, "enrollment-1:step-2",
		conversationapi.SendMessageRequest{ConnectionId: "conn-1", IsAutomated: true})
	if err != nil {
		t.Fatalf("SendOnce: %v", err)
	}
	if message.Id != "msg-1" {
		t.Errorf("message = %+v", message)
	}
	if len(*sent) != 1 {
		t.Fatalf("host calls = %d, want 1", len(*sent))
	}
	envelope := (*sent)[0]
	if envelope.Method != "POST" || envelope.Path != "/conversations/v1/messages/send" {
		t.Errorf("request = %s %s", envelope.Method, envelope.Path)
	}
	if got := envelope.Headers["Idempotency-Key"]; got != "enrollment-1:step-2" {
		t.Errorf("Idempotency-Key = %q", got)
	}
	if !strings.Contains(string(envelope.Body), `"is_automated":true`) {
		t.Errorf("body = %s, want is_automated", envelope.Body)
	}
}

// The same for a channel action, and a plain call sends no key at all.
func TestPlatform_PerformOnce_SendsIdempotencyKeyToTheHost(t *testing.T) {
	sent := capturePlatform(t, 200, `{"id":"action-1","status":"performed"}`)
	request := conversationapi.PerformChannelActionRequest{ConnectionId: "conn-1", ActionType: conversationmodel.ChannelActionTypeProfileVisit}

	if _, err := Conversation.ChannelActions.PerformOnce(Context{OrgId: "org-1"}, "enrollment-1:visit", request); err != nil {
		t.Fatalf("PerformOnce: %v", err)
	}
	if _, err := Conversation.ChannelActions.Perform(Context{OrgId: "org-1"}, request); err != nil {
		t.Fatalf("Perform: %v", err)
	}
	if len(*sent) != 2 {
		t.Fatalf("host calls = %d, want 2", len(*sent))
	}
	if keyed := (*sent)[0]; keyed.Path != "/conversations/v1/channel-actions" || keyed.Headers["Idempotency-Key"] != "enrollment-1:visit" {
		t.Errorf("keyed request = %s %v", keyed.Path, keyed.Headers)
	}
	if _, isSet := (*sent)[1].Headers["Idempotency-Key"]; isSet {
		t.Errorf("a plain Perform must send no key: %v", (*sent)[1].Headers)
	}
}

func TestPlatform_ChangedRecordIsPreconditionFailed(t *testing.T) {
	capturePlatform(t, 412, `{"code":"record_precondition_failed","message":"changed"}`)
	read := datamodel.Record{"id": "t1", "updated_at": "2026-12-25T10:04:11.482913Z"}

	_, err := Data.Records.UpdateIfUnchanged(Context{OrgId: "org-1"}, "task", read, datamodel.Record{"claimed_by": "ava"})

	if !sdk.IsPreconditionFailed(err) {
		t.Fatalf("err = %v, want a 412 the SDK recognises", err)
	}
}
