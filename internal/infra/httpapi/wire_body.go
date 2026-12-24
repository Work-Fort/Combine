package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"
)

// maxWireBody bounds a request body that is read whole. Issue and pull request
// texts are far below it.
const maxWireBody = 8 << 20

// readWireBody decodes the request body into m and returns it as sent. It
// answers 400 and returns false when the body is not a valid m or is larger
// than maxWireBody.
func readWireBody(w http.ResponseWriter, r *http.Request, m proto.Message) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWireBody))
	if err == nil {
		err = wire.Unmarshal(body, m)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return nil, false
	}
	return body, true
}

// stringList returns the strings of l. The result is nil only when l is
// missing, and false when an element is not a string.
func stringList(l *structpb.ListValue) ([]string, bool) {
	if l == nil {
		return nil, true
	}
	out := make([]string, len(l.Values))
	for i, v := range l.Values {
		s, ok := v.Kind.(*structpb.Value_StringValue)
		if !ok {
			return nil, false
		}
		out[i] = s.StringValue
	}
	return out, true
}

// unmarshalStrict is wire.Unmarshal for bodies whose misspelled keys must not
// pass unnoticed. It returns the members of the body as they were written.
func unmarshalStrict(body []byte, m proto.Message) (map[string]json.RawMessage, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return nil, err
	}
	if members == nil {
		return nil, nil // null
	}
	fields := m.ProtoReflect().Descriptor().Fields()
	for key := range members {
		if fields.ByName(protoreflect.Name(key)) == nil {
			return nil, fmt.Errorf("json: unknown field %q", key)
		}
	}
	return members, wire.Unmarshal(body, m)
}

// decodePlainBody decodes the request body into m as encoding/json did before
// the body had a Proto type: a key may differ from its field in case, and null
// is the same as a missing field. Unknown keys, at any depth, are an error if
// strict, and otherwise ignored. The error may repeat what was sent, so it is
// not for answers or logs.
func decodePlainBody(w http.ResponseWriter, r *http.Request, limit int64, m proto.Message, strict bool) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return err
	}
	if body, err = protoKeys(body, m.ProtoReflect().Descriptor(), strict); err != nil {
		return err
	}
	return wire.Unmarshal(body, m)
}

// protoKeys returns the JSON object body with the field names of desc as keys.
func protoKeys(body json.RawMessage, desc protoreflect.MessageDescriptor, strict bool) (json.RawMessage, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return nil, err
	}
	if members == nil {
		return nil, errors.New("json: null instead of an object")
	}
	out := make(map[string]json.RawMessage, len(members))
	for key, val := range members {
		fd := fieldNamed(desc, key)
		if fd == nil {
			if strict {
				return nil, fmt.Errorf("json: unknown field %q", key)
			}
			continue
		}
		name := string(fd.Name())
		if _, twice := out[name]; twice {
			return nil, fmt.Errorf("json: field %q is there twice", name)
		}
		if msg := fd.Message(); msg != nil && !fd.IsMap() && msg.ParentFile().Package() != "google.protobuf" && string(val) != "null" {
			var err error
			if val, err = protoFieldKeys(val, fd, strict); err != nil {
				return nil, err
			}
		}
		out[name] = val
	}
	return json.Marshal(out)
}

// protoFieldKeys is protoKeys for the value of a message field.
func protoFieldKeys(val json.RawMessage, fd protoreflect.FieldDescriptor, strict bool) (json.RawMessage, error) {
	if !fd.IsList() {
		return protoKeys(val, fd.Message(), strict)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(val, &items); err != nil {
		return nil, err
	}
	for i := range items {
		var err error
		if items[i], err = protoKeys(items[i], fd.Message(), strict); err != nil {
			return nil, err
		}
	}
	return json.Marshal(items)
}

// fieldNamed returns the field of desc called key, in any case, or nil.
func fieldNamed(desc protoreflect.MessageDescriptor, key string) protoreflect.FieldDescriptor {
	if fd := desc.Fields().ByName(protoreflect.Name(key)); fd != nil {
		return fd
	}
	for i := range desc.Fields().Len() {
		if fd := desc.Fields().Get(i); strings.EqualFold(string(fd.Name()), key) {
			return fd
		}
	}
	return nil
}
