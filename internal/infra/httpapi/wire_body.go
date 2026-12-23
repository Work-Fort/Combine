package web

import (
	"io"
	"net/http"

	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
)

// readWireBody decodes the request body into m and returns it as sent. It
// answers 400 and returns false when the body is not a valid m.
func readWireBody(w http.ResponseWriter, r *http.Request, m proto.Message) ([]byte, bool) {
	body, err := io.ReadAll(r.Body)
	if err == nil {
		err = wire.Unmarshal(body, m)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return nil, false
	}
	return body, true
}
