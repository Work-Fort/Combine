package web

import (
	"io"
	"net/http"

	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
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
