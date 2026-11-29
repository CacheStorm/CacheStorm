package command

import "github.com/cachestorm/cachestorm/internal/acl"

// killUserClients is ACLFreeUserAndKillClients: the clients authenticated
// as a deleted user are closed, and so are those still holding Pub/Sub
// subscriptions made as it before they authenticated as someone else (Redis
// 8.12). The calling client gets its reply first.
func killUserClients(ctx *Context, username string) {
	h := clientHooksFor(ctx)
	if h == nil || h.Kill == nil {
		return
	}
	h.Kill(ctx.ClientID, ClientFilter{User: username})
	if ps := ctx.Store.GetPubSub(); ps != nil {
		if ids := ps.ClientsOwning(username, nil); len(ids) > 0 {
			h.Kill(ctx.ClientID, ClientFilter{IDs: ids})
		}
	}
}

// killDeniedSubscribers is ACLKillPubsubClientsIfNeeded: when a user's new
// channel permissions do not cover the old ones, the clients holding a
// subscription made as that user which the new ones refuse are closed.
func killDeniedSubscribers(ctx *Context, username string, before, after acl.ChannelRules) {
	upcoming, kept := acl.UpcomingChannels(before, after)
	if kept {
		return
	}
	h := clientHooksFor(ctx)
	ps := ctx.Store.GetPubSub()
	if h == nil || h.Kill == nil || ps == nil {
		return
	}
	ids := ps.ClientsOwning(username, func(name string, pattern bool) bool {
		return !acl.ChannelAllowedBy(upcoming, name, pattern)
	})
	if len(ids) > 0 {
		h.Kill(ctx.ClientID, ClientFilter{IDs: ids})
	}
}
