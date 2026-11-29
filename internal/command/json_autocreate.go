package command

import (
	"errors"
	"strconv"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// RedisJSON 8.12's two module settings. json-auto-create-deep-paths makes
// the JSON writes create the missing object levels along their path
// (store.PrepareAutoCreate): JSON.SET, JSON.MERGE and JSON.MSET with their
// value at the end, also building a new document from a path of object
// keys; JSON.NUMINCRBY, JSON.STRAPPEND, JSON.ARRAPPEND and JSON.ARRINSERT
// at index 0 with a seed (0, "" or []) their operation then applies to.
//
// json-legacy-rdb-depth-limit limits how deep a document RedisJSON loads
// from its legacy RDB format (ReJSON-RL encoding version 0, RedisJSON 1.x)
// may nest. CacheStorm does not read that format at all (an RDB holding it
// fails to load), so the setting is only kept for CONFIG GET and SET.
//
// RedisJSON replicates every write verbatim, so a replica whose setting is
// off does not create what its master created and its documents diverge.
// CacheStorm instead records a write that created something as the
// documents it left (JSON.SET key $ doc, or JSON.MSET), which every replica
// and the AOF apply the same way whatever their own setting.

var jsonAutoCreate atomic.Bool

func init() {
	configParams["json-auto-create-deep-paths"] = &configParam{kind: cfgBool, def: "no", applyText: func(v string) {
		jsonAutoCreate.Store(v == "yes")
	}}
	configParams["json-legacy-rdb-depth-limit"] = boolParam("no")
}

// jsonPropagateDoc records the command as a JSON.SET of key's whole
// document; the caller holds the document's lock.
func jsonPropagateDoc(ctx *Context, key string, root *store.JNode) {
	ctx.PropagateAs(ExecutedCommand{Name: "JSON.SET", Args: [][]byte{[]byte(key), []byte("$"), store.AppendJSON(nil, root)}, DB: ctx.DB})
}

// jsonNewDocument is the document JSON.SET and JSON.MERGE create at an
// absent key: the value at the root, or, with auto-creation, inside the
// objects a path of object keys names; any other path is errJSONRootOnly.
func jsonNewDocument(pathText string, value *store.JNode) (doc *store.JNode, chain bool, err error) {
	if jsonRootText(pathText) {
		return value, false, nil
	}
	if !jsonAutoCreate.Load() {
		return nil, false, errJSONRootOnly
	}
	path, err := store.ParseJSONPathNoProjection(pathText)
	if err != nil {
		return nil, false, err
	}
	keys, ok := path.RootKeyChain()
	if !ok {
		return nil, false, errJSONRootOnly
	}
	doc, err = store.NestInObjects(keys, value)
	return doc, err == nil, err
}

// jsonSetNewDocument stores doc at the absent key as JSON.SET and
// JSON.MERGE do; one built from a path is recorded as itself.
func jsonSetNewDocument(ctx *Context, key, pathText string, value *store.JNode) error {
	doc, chain, err := jsonNewDocument(pathText, value)
	if err != nil {
		return ctx.WriteError(err)
	}
	if chain {
		jsonPropagateDoc(ctx, key, doc)
	}
	if err := ctx.Store.Set(key, &store.JSONValue{Root: doc}, store.SetOptions{}); err != nil {
		return ctx.WriteError(err)
	}
	jsonNotify(ctx, key)
	return ctx.WriteOK()
}

// jsonAutoWrite is jsonWrite for a write with auto-creation, which records
// nothing when it changes nothing: a replica with the setting off could
// answer the command with an error where it answered nil (JSON.SET
// $.*.n 1 NX when every n exists), and an error stops an AOF replay.
func jsonAutoWrite(ctx *Context, key string, jv *store.JSONValue, fn func() bool) {
	changed := false
	jsonWrite(ctx, key, jv, func() bool {
		changed = fn()
		return changed
	})
	if !changed {
		ctx.PropagateAs()
	}
}

// jsonExistingTargets returns the targets already in the document.
func jsonExistingTargets(targets []store.JSONWriteTarget) (existing []store.JSONMatch) {
	for _, t := range targets {
		if t.Node != nil {
			existing = append(existing, store.JSONMatch{Node: t.Node, Path: t.Path})
		}
	}
	return existing
}

// jsonSetAutoCreate is JSON.SET into an existing document with
// auto-creation: the existing targets are replaced (none with NX) and the
// missing ones created (none with XX).
func jsonSetAutoCreate(ctx *Context, key string, jv *store.JSONValue, pathText string, value *store.JNode, nx, xx bool) error {
	// RedisJSON 8.12 takes any path here, a legacy one that is not static
	// included.
	path, err := store.ParseJSONPathNoProjection(pathText)
	if err != nil {
		return ctx.WriteError(err)
	}
	var reply *resp.Value
	jsonAutoWrite(ctx, key, jv, func() bool {
		if xx {
			updates := store.TopLevel(path.EvalPaths(jv.Root))
			if len(updates) == 0 {
				reply = resp.NullBulkString()
				return false
			}
			n := jsonApplyCount(jv, updates, jsonOnceThenClones(value))
			reply = resp.NullBulkString()
			if n == len(updates) {
				reply = resp.SimpleString("OK")
			}
			if n > 0 && path.Legacy && !path.Static() {
				jsonPropagateDoc(ctx, key, jv.Root)
			}
			return n > 0
		}
		targets, additions, buildErr, err := path.PrepareAutoCreate(jv.Root, value, !nx)
		if err != nil {
			reply = resp.ErrorValue(err.Error())
			return false
		}
		existing := jsonExistingTargets(targets)
		var updates []store.JSONMatch
		if !nx {
			updates = store.TopLevel(existing)
		}
		if len(updates) == 0 && buildErr == nil && len(additions) == 0 {
			reply = resp.NullBulkString()
			// With NX, nothing to create can mean every target exists.
			if !nx || len(existing) == 0 {
				if err := path.NothingToWrite(jv.Root); err != nil {
					reply = resp.ErrorValue(err.Error())
				}
			}
			return false
		}
		created, err := store.AttachJSONAdditions(jv.Root, additions, buildErr)
		if err != nil {
			reply = resp.ErrorValue(err.Error())
			if created > 0 {
				jsonPropagateDoc(ctx, key, jv.Root)
			}
			return created > 0
		}
		n := jsonApplyCount(jv, updates, jsonOnceThenClones(value))
		reply = resp.NullBulkString()
		if n == len(updates) {
			reply = resp.SimpleString("OK")
		}
		changed := created > 0 || n > 0
		// A replica with the setting off refuses a legacy path that is not
		// static, besides not creating anything.
		if created > 0 || changed && path.Legacy && !path.Static() {
			jsonPropagateDoc(ctx, key, jv.Root)
		}
		return changed
	})
	return ctx.WriteValue(reply)
}

// jsonMergeAutoCreate is JSON.MERGE into an existing document with
// auto-creation: the patch is merged into the existing targets and set at
// the created ones.
func jsonMergeAutoCreate(ctx *Context, key string, jv *store.JSONValue, path *store.JSONPath, patch *store.JNode) error {
	var reply *resp.Value
	jsonAutoWrite(ctx, key, jv, func() bool {
		// A patch that is not an object replaces its targets, and whatever
		// would be created under them.
		targets, additions, buildErr, err := path.PrepareAutoCreate(jv.Root, patch, patch.Kind != store.JObject)
		if err != nil {
			reply = resp.ErrorValue(err.Error())
			return false
		}
		updates := jsonExistingTargets(targets)
		if len(updates) == 0 && buildErr == nil && len(additions) == 0 {
			reply = resp.NullBulkString()
			if err := path.NothingToWrite(jv.Root); err != nil {
				reply = resp.ErrorValue(err.Error())
			}
			return false
		}
		created, err := store.AttachJSONAdditions(jv.Root, additions, buildErr)
		if created > 0 {
			defer func() { jsonPropagateDoc(ctx, key, jv.Root) }()
		}
		if err != nil {
			reply = resp.ErrorValue(err.Error())
			return created > 0
		}
		merged := jsonApplyChecked(jv, updates, func(old *store.JNode) *store.JNode { return mergePatch(old, patch) }, func(m store.JSONMatch) bool {
			if m.Node == nil {
				return store.JSONWriteFits(m.Path, patch)
			}
			return store.JSONCanMerge(m.Node, patch, len(m.Path))
		}) > 0
		reply = resp.NullBulkString()
		if created > 0 || merged {
			reply = resp.SimpleString("OK")
		}
		return created > 0 || merged
	})
	return ctx.WriteValue(reply)
}

// cmdJSONMSETAutoCreate is JSON.MSET with auto-creation, as RedisJSON
// 8.12 runs it: the first pass checks every triplet (a key's later
// triplets only for syntax, as earlier ones may create or change what
// they write into), the second writes them in order, each into the
// document the ones before left; a triplet that writes nothing, or not
// everywhere, makes the reply nil.
func cmdJSONMSETAutoCreate(ctx *Context) error {
	type triple struct {
		key   string
		path  *store.JSONPath // nil for the root
		chain []string        // the keys a new document is built from
		value *store.JNode
	}
	var triples []triple
	seen := map[string]bool{}
	// effect says replicas need the documents rather than the command: a
	// replica with the setting off would check or write it differently.
	effect := false
	for i := 0; i < ctx.ArgCount(); i += 3 {
		key := ctx.ArgString(i)
		jv, err := getJSON(ctx, key)
		if err != nil {
			return ctx.WriteError(err)
		}
		later := seen[key]
		seen[key] = true
		t := triple{key: key}
		pathText := ctx.ArgString(i + 1)
		if !jsonRootText(pathText) {
			if t.path, err = store.ParseJSONPathNoProjection(pathText); err != nil {
				return ctx.WriteError(err)
			}
			effect = effect || later || t.path.Legacy && !t.path.Static()
			switch {
			case later:
			case jv != nil:
				jv.RLock()
				if !t.path.HasWriteTarget(jv.Root) {
					err = t.path.NothingToWrite(jv.Root)
				}
				jv.RUnlock()
				if err != nil {
					return ctx.WriteError(err)
				}
			default:
				keys, ok := t.path.RootKeyChain()
				if !ok {
					return ctx.WriteError(errJSONRootOnly)
				}
				t.chain, effect = keys, true
			}
		}
		if t.value, err = parseJSONArg(ctx.Arg(i+2), false); err != nil {
			return ctx.WriteError(err)
		}
		// The new document is built now so that its depth is checked
		// before anything is written.
		if _, err := store.NestInObjects(t.chain, t.value); err != nil {
			return ctx.WriteError(err)
		}
		triples = append(triples, t)
	}
	allUpdated, created := true, false
	var changed []string
	changedSet := map[string]bool{}
	for _, t := range triples {
		jv, err := getJSON(ctx, t.key)
		if err != nil {
			return ctx.WriteError(err)
		}
		updated, any := false, false
		switch {
		case jv != nil && t.path != nil:
			jsonWrite(ctx, t.key, jv, func() bool {
				targets, additions, buildErr, err := t.path.PrepareAutoCreate(jv.Root, t.value, true)
				if err != nil || buildErr != nil {
					// This triplet writes nothing, not even its existing
					// targets; the others go on.
					return false
				}
				updates := store.TopLevel(jsonExistingTargets(targets))
				n, attachErr := store.AttachJSONAdditions(jv.Root, additions, nil)
				applied := jsonApplyCount(jv, updates, jsonOnceThenClones(t.value))
				if len(updates) == 0 {
					updated = attachErr == nil && n > 0
				} else {
					updated = attachErr == nil && applied == len(updates)
				}
				created = created || n > 0
				any = n > 0 || applied > 0
				return any
			})
		case jv != nil:
			jsonWrite(ctx, t.key, jv, func() bool {
				jv.Root = t.value
				return true
			})
			updated, any = true, true
		default:
			doc, _ := store.NestInObjects(t.chain, t.value) //nolint:errcheck // checked in the first pass
			if err := ctx.Store.Set(t.key, &store.JSONValue{Root: doc}, store.SetOptions{}); err != nil {
				return ctx.WriteError(err)
			}
			jsonNotify(ctx, t.key)
			updated, any = true, true
		}
		allUpdated = allUpdated && updated
		if any && !changedSet[t.key] {
			changedSet[t.key] = true
			changed = append(changed, t.key)
		}
	}
	if created || effect {
		var cmds []ExecutedCommand
		if len(changed) > 0 {
			args := make([][]byte, 0, 3*len(changed))
			for _, key := range changed {
				if jv, _ := getJSON(ctx, key); jv != nil { //nolint:errcheck // written above
					args = append(args, []byte(key), []byte("$"), jv.Bytes())
				}
			}
			cmds = append(cmds, ExecutedCommand{Name: "JSON.MSET", Args: args, DB: ctx.DB})
		}
		ctx.PropagateAs(cmds...)
	}
	if !allUpdated {
		return ctx.WriteNullBulkString()
	}
	return ctx.WriteOK()
}

// jsonSeed is what a created target of JSON.NUMINCRBY, JSON.STRAPPEND,
// JSON.ARRAPPEND or JSON.ARRINSERT at index 0 starts out as, and the
// checks of the command's operand made before anything is created.
type jsonSeed struct {
	leaf    *store.JNode
	accepts func(n *store.JNode) bool
	// check validates the operand the command has not parsed yet.
	check func() error
	// items are ARRAPPEND's values, which must fit at their final depth.
	items []*store.JNode
	// insertDepth is ARRINSERT's deepest value, -1 for the others: every
	// target's depth is checked, created or not.
	insertDepth int
	// increment is NUMINCRBY's operand, applied in advance to find an
	// overflow before anything is created.
	increment func() (*store.JNode, error)
}

// jsonSeedTargets resolves the path for a seeded command with
// auto-creation: it creates the missing targets, each holding the seed,
// and returns every target as a match, in the path's order, a value of a
// type the command does not take included. created reports whether the
// document changed, even when err stops the command.
func jsonSeedTargets(jv *store.JSONValue, path *store.JSONPath, seed *jsonSeed) (matches []store.JSONMatch, created bool, err error) {
	targets, additions, buildErr, err := path.PrepareAutoCreate(jv.Root, seed.leaf, false)
	if err != nil {
		return nil, false, err
	}
	maxDepth := -1
	for _, t := range targets {
		if t.Node != nil && !seed.accepts(t.Node) {
			continue
		}
		maxDepth = max(maxDepth, len(t.Path))
		if seed.insertDepth >= 0 && len(t.Path)+1+seed.insertDepth >= store.JSONMaxDepth {
			return nil, false, store.ErrJSONRecursionLimit
		}
	}
	if buildErr == nil && len(additions) == 0 {
		for _, t := range targets {
			matches = append(matches, store.JSONMatch{Node: t.Node, Path: t.Path})
		}
		return matches, false, nil
	}
	// The operand is checked only when something is to be created: a
	// command that creates nothing keeps its replies.
	if seed.check != nil {
		if err := seed.check(); err != nil {
			return nil, false, err
		}
	}
	if maxDepth >= 0 {
		for _, v := range seed.items {
			if maxDepth+1+store.JSONValueDepth(v) >= store.JSONMaxDepth {
				return nil, false, store.ErrJSONRecursionLimit
			}
		}
	}
	if seed.increment != nil {
		if err := jsonCheckIncrements(jv.Root, targets, seed); err != nil {
			return nil, false, err
		}
	}
	n, err := store.AttachJSONAdditions(jv.Root, additions, buildErr)
	if err != nil {
		return nil, n > 0, err
	}
	for _, t := range targets {
		m := store.JSONMatch{Node: t.Node, Path: t.Path}
		if t.Node == nil {
			m, _ = m.Follow(jv.Root)
		}
		matches = append(matches, m)
	}
	return matches, true, nil
}

// jsonCheckIncrements applies NUMINCRBY's increment to every numeric
// target in advance (a created one starts at 0, a repeated one goes on
// from its last result), so that an overflow fails the command before it
// creates anything.
func jsonCheckIncrements(root *store.JNode, targets []store.JSONWriteTarget, seed *jsonSeed) error {
	by, err := seed.increment()
	if err != nil {
		return err
	}
	values := map[string]*store.JNode{}
	for _, t := range targets {
		if t.Node != nil && !seed.accepts(t.Node) {
			continue
		}
		k := jsonTargetKey(t.Path)
		cur, inIntArray := values[k], false
		if cur == nil {
			cur = &store.JNode{Kind: store.JInt}
			if t.Node != nil {
				cur = t.Node
				if m, ok := (store.JSONMatch{Path: t.Path}).Follow(root); ok {
					inIntArray = m.Parent != nil && m.Parent.Kind == store.JArray && store.JSONIntArray(m.Parent.Arr)
				}
			}
		}
		n, err := store.JSONNumOp(cur, by, store.JSONIncr, inIntArray)
		if err != nil {
			if errors.Is(err, store.ErrJSONIntOverflow) {
				return err
			}
			return errJSONNotFinite
		}
		values[k] = n
	}
	return nil
}

func jsonTargetKey(path []store.JSONStep) string {
	b := make([]byte, 0, 16*len(path))
	for _, st := range path {
		if st.IsIndex {
			b = strconv.AppendInt(append(b, 'i'), int64(st.Index), 10)
		} else {
			b = strconv.AppendInt(append(b, 'k'), int64(len(st.Key)), 10)
			b = append(append(b, ':'), st.Key...)
		}
		b = append(b, ';')
	}
	return string(b)
}

func jsonKindIs(kind store.JKind) func(n *store.JNode) bool {
	return func(n *store.JNode) bool { return n.Kind == kind }
}

func jsonEmptyArray() *store.JNode { return &store.JNode{Kind: store.JArray, Arr: []*store.JNode{}} }
