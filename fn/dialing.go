package fn

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	conversationmodel "go.proteos.ai/model/conversation"
	conversationapi "go.proteos.ai/model/conversation/api"
	sdk "go.proteos.ai/sdk"

	dialingmodel "go.proteos.ai/model/dialing"
	dialingapi "go.proteos.ai/model/dialing/api"
)

// Dialing is the dialer surface for hooks and actions: put a planned call on
// a dialer queue, look one up, or withdraw it, or have a voice agent call a
// number right now with PlaceCall. A queue's calls are placed by whoever
// works it: the agent the queue assigns, or a person in a dialer session.
// The platform authorizes every call as the invoking user, with the same
// permissions the web app checks, so there is no ambient bypass. Sessions
// are not offered: a session is a person's live sitting, not something an
// action starts.
var Dialing = dialingAPI{}

type dialingAPI struct{}

// ListQueues returns the dialer queues the invoking user may read, by name.
func (dialingAPI) ListQueues(_ Context) ([]dialingmodel.DialerQueue, error) {
	raw, err := callDecode(transport.dialerQueuesList, []byte("{}"))
	if err != nil {
		return nil, err
	}
	var queues []dialingmodel.DialerQueue
	if err := json.Unmarshal(raw, &queues); err != nil {
		return nil, err
	}
	return queues, nil
}

// AddQueueItem puts one planned call on a queue and returns the stored item.
// Set item.DedupeKey to make the add safe to repeat: with a key the queue
// already knows, the existing item comes back, whatever its status, and no
// second one is added. An archived queue is refused with ErrConflict.
func (dialingAPI) AddQueueItem(_ Context, dialerQueueId string, item dialingapi.CreateDialerQueueItemRequest) (dialingmodel.DialerQueueItem, error) {
	req, err := json.Marshal(struct {
		DialerQueueId string                                  `json:"dialer_queue_id"`
		Item          dialingapi.CreateDialerQueueItemRequest `json:"item"`
	}{dialerQueueId, item})
	if err != nil {
		return dialingmodel.DialerQueueItem{}, err
	}
	return dialerQueueItemCall(transport.dialerQueueItemsCreate, req)
}

// GetQueueItem returns one queue item. Its status says where it stands
// (pending, claimed, completed, canceled) and Result how it ended (reached,
// attempts_used_up, canceled). AttemptCount and the Last* fields sum up its
// calls; LastOutcomeKey is the outcome its last conversation had when the
// item was settled, and the conversation holds any later one.
func (dialingAPI) GetQueueItem(_ Context, dialerQueueItemId string) (dialingmodel.DialerQueueItem, error) {
	req, err := json.Marshal(dialerQueueItemRef{dialerQueueItemId})
	if err != nil {
		return dialingmodel.DialerQueueItem{}, err
	}
	return dialerQueueItemCall(transport.dialerQueueItemsGet, req)
}

// CancelQueueItem withdraws an item and returns it. The row stays, with
// status canceled, and canceling twice changes nothing. An item somebody is
// dialling right now is canceled too: the call on the line finishes and no
// further one is placed. An item whose call was already made is refused with
// ErrConflict.
func (dialingAPI) CancelQueueItem(_ Context, dialerQueueItemId string) (dialingmodel.DialerQueueItem, error) {
	req, err := json.Marshal(dialerQueueItemRef{dialerQueueItemId})
	if err != nil {
		return dialingmodel.DialerQueueItem{}, err
	}
	return dialerQueueItemCall(transport.dialerQueueItemsCancel, req)
}

// PlaceCall has a voice agent call one number now, outside any queue, and
// returns the call's conversation while it rings. The agent must take phone
// calls; Goal says why it calls and Context what it should know. Nothing
// retries the call: put an item on a queue with an assigned agent for that.
// request.DialerQueueItem is ignored, since only a queue names its own item.
// A refusal comes back as ErrBadInput (a missing field, a number the
// contact opted out of), ErrPermissionDenied, ErrNotFound (an unknown agent
// or connection) or ErrConflict.
func (dialingAPI) PlaceCall(ctx Context, request conversationapi.PlaceCallRequest) (conversationmodel.Conversation, error) {
	request.DialerQueueItem = nil
	conversation, err := Conversation.Calls.Place(ctx, request)
	return conversation, sentinelOf(err)
}

// sentinelOf turns a platform client's HTTP refusal into the fn error the
// typed calls return, keeping the service's message.
func sentinelOf(err error) error {
	var refusal *sdk.Error
	if !errors.As(err, &refusal) {
		return err
	}
	var sentinel error
	switch refusal.HTTPStatus {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		sentinel = ErrBadInput
	case http.StatusUnauthorized, http.StatusForbidden:
		sentinel = ErrPermissionDenied
	case http.StatusNotFound:
		sentinel = ErrNotFound
	case http.StatusConflict:
		sentinel = ErrConflict
	default:
		return err
	}
	return fmt.Errorf("%w: %s", sentinel, refusal.Message)
}

type dialerQueueItemRef struct {
	Id string `json:"id"`
}

func dialerQueueItemCall(hostFn func([]byte) ([]byte, error), req []byte) (dialingmodel.DialerQueueItem, error) {
	raw, err := callDecode(hostFn, req)
	if err != nil {
		return dialingmodel.DialerQueueItem{}, err
	}
	var item dialingmodel.DialerQueueItem
	if err := json.Unmarshal(raw, &item); err != nil {
		return dialingmodel.DialerQueueItem{}, err
	}
	return item, nil
}
