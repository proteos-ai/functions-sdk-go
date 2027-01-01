package fn

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	conversationapi "go.proteos.ai/model/conversation/api"
	dialingmodel "go.proteos.ai/model/dialing"
	dialingapi "go.proteos.ai/model/dialing/api"
)

func TestDialing_AddQueueItem_SendsTheQueueAndTheItem(t *testing.T) {
	resetTransport()
	var seen map[string]any
	transport.dialerQueueItemsCreate = func(in []byte) ([]byte, error) {
		_ = json.Unmarshal(in, &seen)
		return okEnvelope(t, map[string]any{"id": "item-1", "status": "pending", "contact_ids": []string{"c-1"}, "priority": 4}), nil
	}
	dueAt := time.Date(2026, 12, 24, 8, 30, 0, 0, time.UTC)
	item, err := Dialing.AddQueueItem(Context{}, "queue-1", dialingapi.CreateDialerQueueItemRequest{
		ContactIds: []string{"c-1"}, Goal: "Book the demo", Priority: 4, DueAt: &dueAt, DedupeKey: "lead:7",
	})
	if err != nil {
		t.Fatalf("AddQueueItem: %v", err)
	}
	want := map[string]any{
		"dialer_queue_id": "queue-1",
		"item": map[string]any{
			"contact_ids": []any{"c-1"}, "goal": "Book the demo", "priority": float64(4),
			"due_at": "2026-12-24T08:30:00Z", "dedupe_key": "lead:7",
		},
	}
	gotJson, _ := json.Marshal(seen)
	wantJson, _ := json.Marshal(want)
	if string(gotJson) != string(wantJson) {
		t.Fatalf("request\n got %s\nwant %s", gotJson, wantJson)
	}
	if item.Id != "item-1" || item.Status != dialingmodel.DialerQueueItemStatusPending || item.Priority != 4 {
		t.Fatalf("unexpected item %+v", item)
	}
}

func TestDialing_GetAndCancelQueueItem_NameTheItem(t *testing.T) {
	resetTransport()
	var got, canceled string
	read := func(target *string, status string) func([]byte) ([]byte, error) {
		return func(in []byte) ([]byte, error) {
			var ref struct{ Id string }
			_ = json.Unmarshal(in, &ref)
			*target = ref.Id
			return okEnvelope(t, map[string]any{"id": ref.Id, "status": status}), nil
		}
	}
	transport.dialerQueueItemsGet = read(&got, "claimed")
	transport.dialerQueueItemsCancel = read(&canceled, "canceled")

	item, err := Dialing.GetQueueItem(Context{}, "item-1")
	if err != nil || got != "item-1" || item.Status != dialingmodel.DialerQueueItemStatusClaimed {
		t.Fatalf("GetQueueItem: id %q, item %+v, err %v", got, item, err)
	}
	item, err = Dialing.CancelQueueItem(Context{}, "item-2")
	if err != nil || canceled != "item-2" || item.Status != dialingmodel.DialerQueueItemStatusCanceled {
		t.Fatalf("CancelQueueItem: id %q, item %+v, err %v", canceled, item, err)
	}
}

func TestDialing_ListQueues(t *testing.T) {
	resetTransport()
	transport.dialerQueuesList = func([]byte) ([]byte, error) {
		return okEnvelope(t, []map[string]any{
			{"id": "queue-1", "name": "Cold leads", "status": "active"},
			{"id": "queue-2", "name": "Renewals", "status": "paused"},
		}), nil
	}
	queues, err := Dialing.ListQueues(Context{})
	if err != nil {
		t.Fatalf("ListQueues: %v", err)
	}
	if len(queues) != 2 || queues[0].Name != "Cold leads" || queues[1].Status != dialingmodel.DialerQueueStatusPaused {
		t.Fatalf("unexpected queues %+v", queues)
	}
}

func TestDialing_RefusalsMapToSentinels(t *testing.T) {
	resetTransport()
	transport.dialerQueueItemsCancel = func([]byte) ([]byte, error) {
		return errEnvelope(t, "conflict", "dialer_queue_item_already_completed: item-1 is completed"), nil
	}
	transport.dialerQueueItemsGet = func([]byte) ([]byte, error) {
		return errEnvelope(t, "not_found", "no such item"), nil
	}
	if _, err := Dialing.CancelQueueItem(Context{}, "item-1"); !errors.Is(err, ErrConflict) {
		t.Errorf("errors.Is(err, ErrConflict) = false; err = %v", err)
	}
	if _, err := Dialing.GetQueueItem(Context{}, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("errors.Is(err, ErrNotFound) = false; err = %v", err)
	}
}

func TestDialing_PlaceCall_PostsTheCallWithoutAQueueItem(t *testing.T) {
	sent := capturePlatform(t, 201, `{"id":"conv-1","channel":"phone"}`)
	conversation, err := Dialing.PlaceCall(Context{OrgId: "org-1"}, conversationapi.PlaceCallRequest{
		ConnectionId: "conn-1", AgentKey: "renewals", ToNumber: "+4930111", Goal: "Ask whether Anna renews.",
		VoicemailAction: "hang_up",
		DialerQueueItem: &conversationapi.PlacedCallItem{Id: "someone-elses-item"},
	})
	if err != nil {
		t.Fatalf("PlaceCall: %v", err)
	}
	if conversation.Id != "conv-1" {
		t.Fatalf("conversation = %+v", conversation)
	}
	envelope := (*sent)[0]
	if envelope.Method != "POST" || envelope.Path != "/conversations/v1/calls" {
		t.Fatalf("request = %s %s", envelope.Method, envelope.Path)
	}
	var body map[string]any
	_ = json.Unmarshal(envelope.Body, &body)
	if body["agent_key"] != "renewals" || body["voicemail_action"] != "hang_up" || body["to_number"] != "+4930111" {
		t.Fatalf("body = %v", body)
	}
	if _, named := body["dialer_queue_item"]; named {
		t.Fatalf("a function cannot name a queue's item: %v", body)
	}
}

func TestDialing_PlaceCall_TurnsRefusalsIntoSentinels(t *testing.T) {
	cases := map[int]error{400: ErrBadInput, 403: ErrPermissionDenied, 404: ErrNotFound, 409: ErrConflict}
	for status, want := range cases {
		capturePlatform(t, status, `{"code":"refused","message":"the contact opted out"}`)
		_, err := Dialing.PlaceCall(Context{}, conversationapi.PlaceCallRequest{})
		if !errors.Is(err, want) {
			t.Fatalf("HTTP %d: got %v, want %v", status, err, want)
		}
	}
}
