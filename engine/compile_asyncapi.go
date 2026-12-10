package engine

import (
	"fmt"
	"slices"
	"strings"

	"github.com/speakeasy-api/openapi/arazzo"
	"github.com/speakeasy-api/openapi/asyncapi"
	"github.com/speakeasy-api/openapi/jsonpointer"
)

// asyncByID resolves an AsyncAPI operation by its key under operations.
func (c *compiler) asyncByID(
	l loc,
	field, source string,
	doc *asyncapi.AsyncAPI,
	id string,
	action *arazzo.StepAction,
) (target, bool) {
	ref, _ := doc.GetOperations().Get(id)
	op := ref.GetObject()
	if op == nil {
		c.fail(l, field, fmt.Errorf("operation %q not found under operations of source description %q", id, source))
		return target{}, false
	}
	ch := op.GetChannel().GetChannel()
	key := channelKey(doc, op.GetChannel())
	if key == "" {
		c.fail(
			l,
			field,
			fmt.Errorf("the channel of operation %q is not one of the channels of source description %q", id, source),
		)
		return target{}, false
	}
	t := target{source: source, kind: asyncKind(action), op: Operation{ID: id, Channel: key}}
	var msgs []*asyncapi.Message
	if refs := op.GetMessages(); refs != nil {
		for _, r := range refs {
			msgs = append(msgs, r.GetMessage())
		}
	} else {
		msgs = channelMessages(ch)
	}
	t.mediaType = contentTypes(doc, msgs)
	return t, true
}

// byChannel resolves a channelPath: `{$sourceDescriptions.<name>.url}#/channels/<key>`
// or `#/components/channels/<key>`.
func (c *compiler) byChannel(l loc, ref string, action *arazzo.StepAction) (target, bool) {
	const field = "channelPath"
	m := operationPathRe.FindStringSubmatch(ref)
	if m == nil {
		c.fail(l, field, fmt.Errorf("malformed channelPath %q", ref))
		return target{}, false
	}
	source := m[1]
	sd := c.loaded(l, field, source)
	if sd == nil {
		return target{}, false
	}
	doc := sd.AsyncAPI
	var tokens []string
	if strings.HasPrefix(m[2], "/") {
		for _, t := range strings.Split(m[2][1:], "/") {
			tokens = append(tokens, jsonpointer.UnescapeString(t))
		}
	}
	var ch *asyncapi.ReferencedChannel
	switch {
	case len(tokens) == 2 && tokens[0] == "channels":
		ch, _ = doc.GetChannels().Get(tokens[1])
	case len(tokens) == 3 && tokens[0] == "components" && tokens[1] == "channels":
		ch, _ = doc.GetComponents().GetChannels().Get(tokens[2])
	}
	if ch.GetObject() == nil {
		c.fail(l, field, fmt.Errorf("%q does not reference a channel", ref))
		return target{}, false
	}
	t := target{source: source, kind: asyncKind(action), op: Operation{Channel: tokens[len(tokens)-1]}}
	t.mediaType = contentTypes(doc, channelMessages(ch.GetObject()))
	return t, true
}

func asyncKind(action *arazzo.StepAction) CallKind {
	if action != nil && *action == arazzo.StepActionReceive {
		return KindReceive
	}
	return KindSend
}

// channelKey is the key under the document's channels of the channel ref
// points to: from a `#/channels/<key>` reference, else by the channel it
// resolved to; empty if neither identifies one.
func channelKey(doc *asyncapi.AsyncAPI, ref *asyncapi.ReferenceObject) string {
	if key, ok := strings.CutPrefix(string(ref.GetReference()), "#/channels/"); ok && !strings.Contains(key, "/") {
		key = jsonpointer.UnescapeString(key)
		if _, found := doc.GetChannels().Get(key); found {
			return key
		}
	}
	ch := ref.GetChannel()
	for key, c := range doc.GetChannels().All() {
		if ch != nil && c.GetObject() == ch {
			return key
		}
	}
	return ""
}

func channelMessages(ch *asyncapi.Channel) []*asyncapi.Message {
	var msgs []*asyncapi.Message
	for _, ref := range ch.GetMessages().All() {
		msgs = append(msgs, ref.GetObject())
	}
	return msgs
}

// contentTypes lists the messages' content types, else the document default, in order, once each.
func contentTypes(doc *asyncapi.AsyncAPI, msgs []*asyncapi.Message) []string {
	var out []string
	for _, m := range msgs {
		ct := m.GetEffective().GetContentType()
		if ct == "" {
			ct = doc.GetDefaultContentType()
		}
		if ct != "" && !slices.Contains(out, ct) {
			out = append(out, ct)
		}
	}
	return out
}
