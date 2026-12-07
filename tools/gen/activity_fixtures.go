package main

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/ids"
)

type activityFixture struct {
	// Envelope and wire boundaries are synthetic serialized-budget vectors,
	// not domain-identity fixtures; all cases carry real Halvo ID shapes.
	BudgetOnly     bool           `yaml:"budget_only" json:"budget_only"`
	Name           string         `yaml:"name" json:"name"`
	Description    string         `yaml:"description" json:"description"`
	Event          string         `yaml:"event" json:"event"`
	Properties     map[string]any `yaml:"properties" json:"properties"`
	CanonicalBytes int            `yaml:"canonical_bytes" json:"canonical_bytes"`
	EventBytes     int            `yaml:"event_bytes" json:"event_bytes"`
	// WireBytes is proto.Size of node_event as daemonv1.ActivityEvent (D53).
	WireBytes      int            `yaml:"wire_bytes" json:"wire_bytes"`
	Valid          bool           `yaml:"valid" json:"valid"`
	NodeEvent      map[string]any `yaml:"node_event" json:"node_event"`
	StoredEvent    map[string]any `yaml:"stored_event" json:"stored_event"`
	WebhookPayload map[string]any `yaml:"webhook_payload" json:"webhook_payload"`
}

func validateFixtureProperties(e activityEntry, values map[string]any) error {
	if len(values) != len(e.Properties) || len(values) > 16 {
		return fmt.Errorf("wrong property keys")
	}
	for k, p := range e.Properties {
		v, exists := values[k]
		if !exists {
			return fmt.Errorf("missing property")
		}
		valid := false
		switch p.Type {
		case "string", "id":
			s, ok := v.(string)
			valid = ok && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
			if p.Type == "string" {
				valid = valid && len(s) <= p.MaxLen && (len(p.Values) == 0 || slices.Contains(p.Values, s))
			} else {
				valid = valid && ids.Valid(ids.Prefix(p.Prefix), s)
			}
		case "int":
			switch n := v.(type) {
			case int, int64:
				valid = true
			case uint64:
				valid = n <= 9223372036854775807
			}
		case "bool":
			_, valid = v.(bool)
		case "string_list":
			a, ok := v.([]any)
			valid = ok && len(a) <= p.MaxItems
			for _, item := range a {
				s, ok := item.(string)
				valid = valid && ok && utf8.ValidString(s) && !strings.ContainsRune(s, 0) && len(s) <= p.MaxLen
			}
		}
		if !valid {
			return fmt.Errorf("invalid property: %s", k)
		}
	}
	b, err := activityCanonical(values)
	if err != nil {
		return err
	}
	if len(b) > 12288 {
		return fmt.Errorf("properties budget exceeded")
	}
	return nil
}

func parseActivityFixtures(r io.Reader, entries []activityEntry) ([]byte, error) {
	var c struct {
		Fixtures []activityFixture `yaml:"fixtures" json:"fixtures"`
	}
	if err := decodeTypedCatalog(r, &c); err != nil {
		return nil, err
	}
	if len(c.Fixtures) == 0 {
		return nil, fmt.Errorf("empty activity fixtures")
	}
	seen := map[string]bool{}
	for _, f := range c.Fixtures {
		if seen[f.Name] || f.Name == "" || strings.TrimSpace(f.Description) == "" || f.WireBytes < 1 {
			return nil, fmt.Errorf("duplicate, undescribed or unmeasured fixture")
		}
		if err := checkStoredEnvelopeShape(f.StoredEvent); err != nil {
			return nil, fmt.Errorf("fixture %s: %w", f.Name, err)
		}
		seen[f.Name] = true
		var e *activityEntry
		for i := range entries {
			if entries[i].Name == f.Event {
				e = &entries[i]
				break
			}
		}
		if e == nil {
			return nil, fmt.Errorf("unknown fixture event")
		}
		canonical, err := activityCanonical(f.Properties)
		if err != nil {
			return nil, err
		}
		if len(canonical) != f.CanonicalBytes {
			return nil, fmt.Errorf("fixture %s canonical bytes: %d != %d", f.Name, len(canonical), f.CanonicalBytes)
		}
		stored, err := activityCanonical(f.StoredEvent)
		if err != nil {
			return nil, err
		}
		if len(stored) != f.EventBytes {
			return nil, fmt.Errorf("fixture %s event bytes: %d != %d", f.Name, len(stored), f.EventBytes)
		}
		valid := validateFixtureProperties(*e, f.Properties) == nil && len(stored) <= 16384 && f.WireBytes <= 16384
		if valid != f.Valid {
			return nil, fmt.Errorf("fixture %s budget expectation differs", f.Name)
		}
		for _, envelope := range []map[string]any{f.StoredEvent, f.WebhookPayload} {
			p, err := activityCanonical(envelope["properties"])
			if err != nil || !bytes.Equal(p, canonical) {
				return nil, fmt.Errorf("fixture %s roundtrip mismatch", f.Name)
			}
			if envelope["event"] != f.Event {
				return nil, fmt.Errorf("fixture event mismatch")
			}
		}
		// Typed wire properties must reconstruct the same object, never JSON-in-string.
		wire := map[string]any{}
		props, ok := f.NodeEvent["properties"].([]any)
		if !ok {
			return nil, fmt.Errorf("missing wire properties")
		}
		for _, p := range props {
			m, ok := p.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("invalid wire property")
			}
			key, ok := m["key"].(string)
			if !ok || wire[key] != nil || len(m) != 2 {
				return nil, fmt.Errorf("invalid wire key or oneof")
			}
			for _, kind := range []string{"s", "i", "b", "list"} {
				if v, exists := m[kind]; exists {
					if kind == "list" {
						l, ok := v.(map[string]any)
						if !ok || len(l) != 1 {
							return nil, fmt.Errorf("invalid wire list")
						}
						v = l["values"]
					}
					wire[key] = v
				}
			}
		}
		wireJSON, err := activityCanonical(wire)
		if err != nil || !bytes.Equal(wireJSON, canonical) {
			return nil, fmt.Errorf("fixture %s wire roundtrip mismatch", f.Name)
		}
		if f.NodeEvent["event"] != f.Event {
			return nil, fmt.Errorf("wire event mismatch")
		}
	}
	return activityCanonical(c)
}

// storedEnvelopeKeys are exactly the gen/activity CanonicalEnvelope fields
// (D53, N5): a stored_event is the measured object, built only from Event.
var storedEnvelopeKeys = []string{"actor", "batch_id", "clock_adjusted", "event", "ip", "occurred_at", "properties", "received_at", "reported_by_node", "scope", "server_id", "subjects", "user_agent"}

func checkStoredEnvelopeShape(stored map[string]any) error {
	keys := func(m map[string]any) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	if !slices.Equal(keys(stored), storedEnvelopeKeys) {
		return fmt.Errorf("stored_event fields differ from the canonical envelope")
	}
	// A frozen vector never relies on an out-of-schema value: batch_id and ip
	// follow the read schema (64, 45 bytes), user_agent D1 (255 bytes).
	for key, limit := range map[string]int{"batch_id": 64, "ip": 45, "user_agent": 255} {
		if v, isString := stored[key].(string); (stored[key] != nil && !isString) || len(v) > limit {
			return fmt.Errorf("stored_event %s exceeds its schema bound", key)
		}
	}
	actor, ok := stored["actor"].(map[string]any)
	if !ok || !slices.Equal(keys(actor), []string{"id", "is_admin", "kind"}) {
		return fmt.Errorf("stored_event actor differs from the canonical envelope")
	}
	subjects, ok := stored["subjects"].([]any)
	if !ok || len(subjects) > 32 {
		return fmt.Errorf("stored_event subjects differ from the canonical envelope")
	}
	for _, s := range subjects {
		subject, ok := s.(map[string]any)
		if !ok || !slices.Equal(keys(subject), []string{"id", "type"}) {
			return fmt.Errorf("stored_event subject differs from the canonical envelope")
		}
	}
	return nil
}
