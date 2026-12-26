package command

// killUserClients closes the clients authenticated as a deleted user, and
// those still holding Pub/Sub subscriptions made as that user before they
// authenticated as someone else. The calling client gets its reply first.
func killUserClients(ctx *Context, username string) {
	h := clientHooksFor(ctx)
	if h == nil || h.Kill == nil {
		return
	}
	// A filter without a user is for every client. A user without a name can
	// be left out: DeleteUser took all permissions from whoever is that user.
	if username != "" {
		h.Kill(ctx.ClientID, ClientFilter{User: username})
	}
	killSubscribers(ctx, username, nil)
}

// killSubscribers closes the clients holding a subscription made as username
// that lost picks, or any when lost is nil.
func killSubscribers(ctx *Context, username string, lost func(name string, pattern bool) bool) {
	h := clientHooksFor(ctx)
	ps := ctx.Store.GetPubSub()
	if h == nil || h.Kill == nil || ps == nil {
		return
	}
	if ids := ps.ClientsOwning(username, lost); len(ids) > 0 {
		h.Kill(ctx.ClientID, ClientFilter{IDs: ids})
	}
}
