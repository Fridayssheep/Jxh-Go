package bot

import "context"

// GroupMessageHandler is one step in the ordered group-message pipeline. A
// handler returns handled=true when the message has been answered or otherwise
// consumed; later handlers must not run.
type GroupMessageHandler interface {
	Name() string
	Handle(context.Context, GroupMessage) (handled bool, err error)
}

type messageHandlerFunc struct {
	name string
	fn   func(context.Context, GroupMessage) (bool, error)
}

func (h messageHandlerFunc) Name() string {
	return h.name
}

func (h messageHandlerFunc) Handle(ctx context.Context, msg GroupMessage) (bool, error) {
	return h.fn(ctx, msg)
}
