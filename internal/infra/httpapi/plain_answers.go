package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Answers that were hand-written JSON before they had a Proto type keep that
// form for their readers: 64-bit integers are JSON numbers, and empty fields
// are sent, except those listed here. writeProto sends the wire form instead.

// leftOutWhenEmpty lists, by message, the fields that are not sent when empty.
// Fields that know whether they are set are only sent when they are.
var leftOutWhenEmpty = map[protoreflect.Name][]protoreflect.Name{
	"ApiError": {"code", "head_sha", "merge_sha"},
	"Repo": {
		"upstream_url", "upstream_public_branches", "upstream_public_tags", "upstream_sync_mode", "upstream_allow_trunk_push",
		"upstream_last_sync_status", "upstream_last_sync_error", "upstream_allow_trunk_force_push", "default_branch",
		"id", "project_id", "merge_policy", "merge_policy_revision",
		"http_url", "ssh_url",
	},
	"RepoUpstream":                    {"last_sync_status", "last_sync_error"},
	"UpstreamEventSource":             {"error"},
	"SyncUpstreamResponse":            {"branches", "tags"},
	"RefSyncChange":                   {"old_oid", "new_oid", "reason"},
	"UnpublishBranchResponse":         {"commit", "already_gone"},
	"RepoDiff":                        {"merge_base_sha"},
	"DiffFile":                        {"old_path", "old_sha", "new_sha"},
	"DiffLine":                        {"old_line", "new_line"},
	"CompareRefsResponse":             {"merge_base_sha"},
	"FileLine":                        {"truncated"},
	"PullRequest":                     {"base_sha", "head_sha", "merge_base_sha", "review_state", "ci_state"},
	"PullRequestFile":                 {"old_path"},
	"ForgeState":                      {"unknown"},
	"ForgeRepoSettings":               {"merge_methods", "unknown"},
	"ForgeBranchRule":                 {"unknown", "unmodeled"},
	"ForgeDesired":                    {"note"},
	"ForgeDriftReport":                {"error"},
	"DispatchCiWorkflowResponse":      {"run_id", "html_url", "note"},
	"RedeliverWebhookResponse":        {"error"},
	"RedeliverFailedWebhooksResponse": {"error"},
	"CombineHealthCheck":              {"message"},
	"CombinePolicy":                   {"warnings"},
	"CombinePolicyRevision":           {"warnings"},
	"CombinePolicyRuleEntry":          {"id", "description", "repo", "capabilities", "branches", "grants"},
	"Grant":                           {"scope"},
	"CheckCombinePolicyResponse":      {"note"},
	"CurrentUser":                     {"type", "scopes", "super_admin_note"},
}

// nullWhenUnset lists, by message, the fields that are sent as null when unset.
var nullWhenUnset = map[protoreflect.Name][]protoreflect.Name{
	"ForgeDesiredSettings":        {"branch_rules"},
	"CombinePolicyTeamSync":       {"last_success", "age_seconds", "last_attempt"},
	"CombineApiKey":               {"expires_at"},
	"CreateCombineApiKeyResponse": {"expires_at"},
}

func writePlain(w http.ResponseWriter, r *http.Request, status int, m proto.Message) {
	body, err := appendPlain(nil, m.ProtoReflect())
	if err != nil {
		writeEncodeError(w, r, err)
		return
	}
	writeJSONBody(w, status, append(body, '\n'))
}

// writePlainList answers with a JSON array of messages, without their fields
// skip.
func writePlainList[M proto.Message](w http.ResponseWriter, r *http.Request, status int, list []M, skip ...protoreflect.Name) {
	body := []byte{'['}
	for i, m := range list {
		if i > 0 {
			body = append(body, ',')
		}
		var err error
		if body, err = appendPlain(body, m.ProtoReflect(), skip...); err != nil {
			writeEncodeError(w, r, err)
			return
		}
	}
	writeJSONBody(w, status, append(body, ']', '\n'))
}

// appendPlain appends the plain form of m, without the fields skip.
func appendPlain(b []byte, m protoreflect.Message, skip ...protoreflect.Name) ([]byte, error) {
	switch v := m.Interface().(type) {
	case *timestamppb.Timestamp:
		return v.AsTime().AppendFormat(append(b, '"'), time.RFC3339Nano+`"`), nil
	case *structpb.ListValue, *structpb.Struct, *structpb.Value:
		return appendJSON(b, v)
	}
	desc := m.Descriptor()
	leftOut, null := leftOutWhenEmpty[desc.Name()], nullWhenUnset[desc.Name()]
	b = append(b, '{')
	first := true
	for i := range desc.Fields().Len() {
		fd := desc.Fields().Get(i)
		if slices.Contains(skip, fd.Name()) {
			continue
		}
		isNull := false
		if !m.Has(fd) {
			isNull = slices.Contains(null, fd.Name())
			if !isNull && (fd.HasPresence() || slices.Contains(leftOut, fd.Name())) {
				continue
			}
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = append(append(append(b, '"'), fd.Name()...), '"', ':')
		if isNull {
			b = append(b, "null"...)
			continue
		}
		var err error
		if b, err = appendPlainField(b, fd, m.Get(fd)); err != nil {
			return nil, err
		}
	}
	return append(b, '}'), nil
}

func appendPlainField(b []byte, fd protoreflect.FieldDescriptor, v protoreflect.Value) ([]byte, error) {
	if fd.IsMap() {
		return appendPlainMap(b, fd, v.Map())
	}
	if !fd.IsList() {
		return appendPlainValue(b, fd, v)
	}
	b = append(b, '[')
	for i, l := 0, v.List(); i < l.Len(); i++ {
		if i > 0 {
			b = append(b, ',')
		}
		var err error
		if b, err = appendPlainValue(b, fd, l.Get(i)); err != nil {
			return nil, err
		}
	}
	return append(b, ']'), nil
}

// appendPlainMap appends a map with string keys, in their order.
func appendPlainMap(b []byte, fd protoreflect.FieldDescriptor, m protoreflect.Map) ([]byte, error) {
	if fd.MapKey().Kind() != protoreflect.StringKind {
		return nil, fmt.Errorf("%s: %s keys have no plain form", fd.FullName(), fd.MapKey().Kind())
	}
	keys := make([]string, 0, m.Len())
	m.Range(func(k protoreflect.MapKey, _ protoreflect.Value) bool {
		keys = append(keys, k.String())
		return true
	})
	slices.Sort(keys)
	b = append(b, '{')
	for i, key := range keys {
		if i > 0 {
			b = append(b, ',')
		}
		var err error
		if b, err = appendJSON(b, key); err != nil {
			return nil, err
		}
		b = append(b, ':')
		if b, err = appendPlainValue(b, fd.MapValue(), m.Get(protoreflect.ValueOfString(key).MapKey())); err != nil {
			return nil, err
		}
	}
	return append(b, '}'), nil
}

func appendPlainValue(b []byte, fd protoreflect.FieldDescriptor, v protoreflect.Value) ([]byte, error) {
	switch fd.Kind() {
	case protoreflect.StringKind:
		// Replaces bytes that aren't UTF-8, as Git data may hold.
		return appendJSON(b, v.String())
	case protoreflect.BoolKind:
		return strconv.AppendBool(b, v.Bool()), nil
	case protoreflect.Int32Kind, protoreflect.Int64Kind:
		return strconv.AppendInt(b, v.Int(), 10), nil
	case protoreflect.EnumKind:
		// By name, and a value without one by number, as in ProtoJSON.
		if val := fd.Enum().Values().ByNumber(v.Enum()); val != nil {
			return appendJSON(b, val.Name())
		}
		return strconv.AppendInt(b, int64(v.Enum()), 10), nil
	case protoreflect.MessageKind:
		return appendPlain(b, v.Message())
	default:
		return nil, fmt.Errorf("%s: %s has no plain form", fd.FullName(), fd.Kind())
	}
}

func appendJSON(b []byte, v any) ([]byte, error) {
	data, err := json.Marshal(v)
	return append(b, bytes.TrimSpace(data)...), err
}
