package execution

import (
	"maps"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/observability"
)

type Origin struct {
	Trace      *observability.Trace
	Source     string
	Person     string
	Attributes map[string]any
}

type EventBus struct {
	Diagnostics observability.Diagnostics
	Announce    observability.Announce
	Now         func() time.Time
}

func (b EventBus) fields(origin Origin) map[string]any {
	fields := map[string]any{
		"trace_id": nil, "span_id": nil, "parent_id": nil, "span": "", "source": nil,
		"person_id": "", "command": "", "workflow": "", "attributes": map[string]any{},
	}
	if origin.Trace != nil {
		fields = origin.Trace.EventFields()
	}
	if origin.Person != "" {
		fields["person_id"] = origin.Person
	}
	if origin.Source != "" {
		fields["source"] = origin.Source
	}
	attributes, _ := fields["attributes"].(map[string]any)
	merged := make(map[string]any, len(attributes)+len(origin.Attributes))
	maps.Copy(merged, attributes)
	maps.Copy(merged, origin.Attributes)
	fields["attributes"] = merged
	fields["timestamp"] = base.FormatRFC3339Opts(b.Now().Local(), base.FractionMicros, false)
	return fields
}

func (b EventBus) Publish(kind string, payload map[string]any, origin Origin) {
	event := b.fields(origin)
	if payload == nil {
		payload = map[string]any{}
	}
	event["kind"], event["type"], event["payload"] = "event", kind, payload
	b.Diagnostics.Record(event)
	if b.Announce != nil {
		b.Announce(event)
	}
}

func (b EventBus) Log(level, message string, origin Origin) {
	event := b.fields(origin)
	event["kind"], event["level"], event["message"] = "log", level, message
	b.Diagnostics.Record(event)
}
