package fn

import (
	"encoding/json"

	dialingmodel "go.proteos.ai/model/dialing"
	dialingapi "go.proteos.ai/model/dialing/api"
)

// Dialing is the dialer surface for hooks and actions: put a planned call on
// a dialer queue, look one up, or withdraw it. Nothing here dials. A person
// works the queue in a dialer session, and their softphone places the call.
// The platform authorizes every call as the invoking user, with the same
// dialer-queues permission the web app checks, so there is no ambient
// bypass. Sessions are not offered: a session is a person's live sitting,
// not something an action starts.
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
// (pending, claimed, completed, canceled); how a connected call ended is on
// the conversation, not on the item.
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
