package web

import (
	"io"
	"net/http"

	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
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
