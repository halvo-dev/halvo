package application

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/webhooks"
)

// The webhooks of Pelican, which are the global ones of Halvo: those of a
// server belong to its members. No answer has the signing secret, and what
// could hold a credential of the receiver is masked: the path of the endpoint
// and the values of the headers.

// ListWebhooks is A87.
func (h *Handler) ListWebhooks(ctx context.Context, call *core.Call) (core.Reply, error) {
	limit := int64(webhooks.MaxPageSize)
	all := map[string]webhooks.Webhook{}
	if scope, _ := call.Query.Text("scope"); scope != webhooks.ScopeServer {
		list, err := core.Walk(ctx, func(ctx context.Context, cursor string) ([]webhooks.Webhook, string, error) {
			page := webhooks.Page{Limit: &limit}
			if cursor != "" {
				page.Cursor = &cursor
			}
			found, err := h.Webhooks.List(ctx, call.Subject, webhooks.Scope{}, page)
			return found.Data, text(found.NextCursor), err
		})
		if err != nil {
			return core.Reply{}, err
		}
		for _, w := range list {
			all[w.ID] = w
		}
	}
	page, meta, err := h.pageByNumber(ctx, call, identity.Webhook, keys(all), nil)
	if err != nil {
		return core.Reply{}, err
	}
	out := compat.ApplicationWebhookPage{Data: make([]compat.ApplicationWebhookItem, 0, len(page)), Meta: meta}
	for _, id := range page {
		item, err := h.webhook(ctx, all[id])
		if err != nil {
			return core.Reply{}, err
		}
		out.Data = append(out.Data, item)
	}
	return core.Reply{Body: out}, nil
}

// ListWebhookTypes is A88.
func (h *Handler) ListWebhookTypes(ctx context.Context, call *core.Call) (core.Reply, error) {
	return core.Reply{Body: compat.WebhookTypeList{Data: []compat.WebhookType{
		{ID: webhooks.TypeRegular, Label: "Regular"}, {ID: webhooks.TypeDiscord, Label: "Discord"},
	}}}, h.Webhooks.CheckRead(ctx, call.Subject, webhooks.Scope{})
}

// ListWebhookEvents is A89. The names are those of Halvo; the events of the
// scope server are the ones that a webhook of a server can have.
func (h *Handler) ListWebhookEvents(ctx context.Context, call *core.Call) (core.Reply, error) {
	names, err := h.Webhooks.Events(ctx, call.Subject, webhooks.Scope{})
	if err != nil {
		return core.Reply{}, err
	}
	scope, ok := call.Query.Text("scope")
	if !ok {
		scope = webhooks.ScopeGlobal
	}
	out := compat.WebhookEventList{Data: []compat.WebhookEvent{}, Meta: compat.WebhookEventMeta{Scope: scope}}
	for _, name := range names {
		event, _ := genactivity.Describe(genactivity.Name(name))
		if scope == webhooks.ScopeServer && (event.Scope != webhooks.ScopeServer || !strings.HasPrefix(name, "server:")) {
			continue
		}
		out.Data = append(out.Data, compat.WebhookEvent{Event: name, Label: strings.TrimSuffix(event.DescriptionEN, ".")})
	}
	return core.Reply{Body: out}, nil
}

// GetWebhook is A90.
func (h *Handler) GetWebhook(ctx context.Context, call *core.Call) (core.Reply, error) {
	w, err := h.storedWebhook(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	item, err := h.webhook(ctx, w)
	return core.Reply{Body: item}, err
}

// CreateWebhook is A91.
func (h *Handler) CreateWebhook(ctx context.Context, call *core.Call) (core.Reply, error) {
	if err := h.Webhooks.CheckManage(ctx, call.Subject, webhooks.Scope{}); err != nil {
		return core.Reply{}, err
	}
	var native jsonbody.Object
	var fields map[string]string
	_, err := core.Decode(call, func(in compat.WebhookRequest) (invalid []core.Invalid) {
		native, fields, invalid = webhookInput(compat.WebhookUpdateRequest(in), nil)
		return invalid
	})
	if err != nil {
		return core.Reply{}, err
	}
	created, err := h.Webhooks.Create(ctx, call.Subject, webhooks.Scope{}, native, webhookOrigin(ctx))
	if err != nil {
		return core.Reply{}, core.RefuseField(err, fields)
	}
	item, err := h.webhook(ctx, created.Webhook) // without the secret
	if err != nil {
		return core.Reply{}, err
	}
	meta, err := h.resource(ctx, call, item.Attributes.ID)
	return core.Reply{Body: compat.ApplicationWebhookCreated{Attributes: item.Attributes, Meta: meta}}, err
}

// UpdateWebhook is A93.
func (h *Handler) UpdateWebhook(ctx context.Context, call *core.Call) (core.Reply, error) {
	stored, err := h.storedWebhook(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	if err := h.Webhooks.CheckManage(ctx, call.Subject, webhooks.Scope{}); err != nil {
		return core.Reply{}, err
	}
	var native jsonbody.Object
	var fields map[string]string
	_, err = core.Decode(call, func(in compat.WebhookUpdateRequest) (invalid []core.Invalid) {
		native, fields, invalid = webhookInput(in, &stored)
		return invalid
	})
	if err != nil {
		return core.Reply{}, err
	}
	changed, err := h.Webhooks.Update(ctx, call.Subject, webhooks.Scope{}, stored.ID, native, webhookOrigin(ctx))
	if err != nil {
		return core.Reply{}, core.RefuseField(err, fields)
	}
	item, err := h.webhook(ctx, changed)
	return core.Reply{Body: item}, err
}

// DeleteWebhook is A94.
func (h *Handler) DeleteWebhook(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Webhook, "webhook")
	if err != nil {
		return core.Reply{}, err
	}
	if err := h.Webhooks.Delete(ctx, call.Subject, webhooks.Scope{}, id, webhookOrigin(ctx)); err != nil {
		return core.Reply{}, err
	}
	h.retire(ctx, identity.Webhook, id)
	return core.Reply{}, nil
}

// TestWebhook is A92. The native service sends its own test event at once, so
// the answer knows whether the receiver got it. The event and the data of a
// request have no effect.
func (h *Handler) TestWebhook(ctx context.Context, call *core.Call) (core.Reply, error) {
	stored, err := h.storedWebhook(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	if _, err := core.Decode[compat.WebhookTestRequest](call); err != nil {
		return core.Reply{}, err
	}
	sent, err := h.Webhooks.Test(ctx, call.Subject, webhooks.Scope{}, stored.ID)
	return core.Reply{Body: compat.WebhookTestResult{Dispatched: sent.StatusCode != nil, Endpoint: stored.EndpointDisplay}}, err
}

func (h *Handler) storedWebhook(ctx context.Context, call *core.Call) (webhooks.Webhook, error) {
	id, err := h.nativeID(ctx, call, identity.Webhook, "webhook")
	if err != nil {
		return webhooks.Webhook{}, err
	}
	return h.Webhooks.Get(ctx, call.Subject, webhooks.Scope{}, id)
}

func webhookOrigin(ctx context.Context) webhooks.Meta {
	client := authz.ClientFrom(ctx)
	return webhooks.Meta{IP: client.IP, UserAgent: activity.UserAgent(client.UserAgent)}
}

func (h *Handler) webhook(ctx context.Context, w webhooks.Webhook) (compat.ApplicationWebhookItem, error) {
	numbers, err := h.Identity.Assign(ctx, identity.Webhook, w.ID)
	if err != nil {
		return compat.ApplicationWebhookItem{}, err
	}
	out := compat.ApplicationWebhook{
		ID: numbers[w.ID].Number, Name: w.Name, Description: w.Description, Endpoint: w.EndpointDisplay, Type: w.Type, TypeAvailable: true, Scope: w.Scope,
		Events: w.Events, Payload: webhookPayload(w.PayloadTemplate), CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt,
	}
	if len(w.Headers) > 0 {
		out.Headers = make(map[string]string, len(w.Headers))
		for _, header := range w.Headers {
			out.Headers[header.Name] = hiddenValue
		}
	}
	return compat.ApplicationWebhookItem{Attributes: out}, nil
}

// webhookPayload is the template of a webhook as the object that it is. A
// template of another form, which only the native API takes, is not shown.
func webhookPayload(template *string) map[string]any {
	var out map[string]any
	if template == nil || json.Unmarshal([]byte(*template), &out) != nil {
		return nil
	}
	return out
}

const (
	// hiddenValue is the value of every header in an answer.
	hiddenValue = "[hidden]"
	// maskedPath ends an endpoint whose path an answer does not show.
	maskedPath = "…"
)

// escapedPath is maskedPath as some clients write it into an address.
var escapedPath = regexp.MustCompile(`(?i)%E2%80%A6`)

// webhookInput is a request as the body of the native API, with the fields for
// the pointers of its refusals. stored is the webhook that the request changes,
// nil for a new one: what is equal to its masked form in an answer stays as it
// is, and a mask that stands for nothing is refused.
func webhookInput(in compat.WebhookUpdateRequest, stored *webhooks.Webhook) (jsonbody.Object, map[string]string, []core.Invalid) {
	out, fields := jsonbody.Object{}, map[string]string{"/payload_template": "payload"}
	var invalid []core.Invalid
	if in.Name.Set {
		out["name"] = in.Name.Value
	}
	if in.Description.Set {
		out["description"] = in.Description.Value // null is empty
	}
	if kind, ok := in.Type.Get(); ok {
		out["type"] = kind
	} else if stored == nil {
		out["type"] = webhooks.TypeRegular
	}
	if in.Events.Set {
		events := make([]any, len(in.Events.Value))
		for i, event := range in.Events.Value {
			events[i] = event
		}
		out["events"] = events
	}
	if endpoint, ok := in.Endpoint.Get(); ok {
		address, masked := unescapedMask(endpoint.Reveal())
		switch {
		case stored != nil && address == stored.EndpointDisplay:
		case masked:
			invalid = append(invalid, invalidFormat("endpoint"))
		default:
			out["endpoint"] = address
		}
	}
	if scope, ok := in.Scope.Get(); ok && scope != webhooks.ScopeGlobal {
		invalid = append(invalid, unknownValue("scope"))
	}
	if _, ok := in.ServerID.Get(); ok {
		invalid = append(invalid, unknownValue("server_id"))
	}
	if in.Payload.Set {
		// The payload that an answer shows is no change, also where that is null
		// for a template that it cannot show.
		if stored == nil || !reflect.DeepEqual(in.Payload.Value, webhookPayload(stored.PayloadTemplate)) {
			template, err := webhookTemplate(in.Payload.Value)
			if err != nil {
				invalid = append(invalid, invalidFormat("payload"))
			}
			out["payload_template"] = template
		}
	}
	if in.Headers.Set {
		headers, wrong := webhookHeaders(in.Headers.Value, stored, fields)
		out["headers"] = headers
		invalid = append(invalid, wrong...)
	}
	return out, fields, invalid
}

// unescapedMask returns an address with the mask as an answer writes it, and
// whether there is one, anywhere.
func unescapedMask(address string) (string, bool) {
	address = escapedPath.ReplaceAllLiteralString(address, maskedPath)
	return address, strings.Contains(address, maskedPath)
}

// webhookTemplate is a payload as the native template, nil for null.
func webhookTemplate(payload map[string]any) (any, error) {
	if payload == nil {
		return nil, nil //nolint:nilnil // null removes the template
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false) // a person reads the template in the panel
	err := encoder.Encode(payload)
	return strings.TrimSpace(out.String()), err
}

// webhookHeaders are the headers of a request for the native API: a list for a
// new webhook, and else what happens to each header, since the request has the
// whole set.
func webhookHeaders(headers map[string]compat.Secret, stored *webhooks.Webhook, fields map[string]string) (any, []core.Invalid) {
	names := map[string][]string{} // by their form without case
	for _, name := range keys(headers) {
		names[strings.ToLower(name)] = append(names[strings.ToLower(name)], name)
	}
	var known []string
	if stored != nil {
		for _, header := range stored.Headers {
			known = append(known, strings.ToLower(header.Name))
		}
	}
	var invalid []core.Invalid
	list, patch := []any{}, jsonbody.Object{}
	for _, name := range keys(headers) {
		field, value, lower := "headers."+name, headers[name].Reveal(), strings.ToLower(name)
		hidden := value == hiddenValue
		if len(names[lower]) > 1 || hidden && !slices.Contains(known, lower) {
			invalid = append(invalid, invalidFormat(field))
			continue
		}
		at := jsonbody.Pointer("/headers", name)
		if stored == nil {
			at = "/headers/" + strconv.Itoa(len(list))
		}
		fields[at], fields[at+"/name"], fields[at+"/value"] = field, field, field
		list = append(list, jsonbody.Object{"name": name, "value": value})
		if patch[name] = (jsonbody.Object{"value": value}); hidden {
			patch[name] = jsonbody.Object{"keep": true}
		}
	}
	if stored == nil {
		return list, invalid
	}
	for _, header := range stored.Headers {
		if len(names[strings.ToLower(header.Name)]) == 0 {
			patch[header.Name] = nil
		}
	}
	return patch, invalid
}
