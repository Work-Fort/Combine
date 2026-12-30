package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/Work-Fort/Proto/wire"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

type cliOptions struct {
	clientCfg apiclient.Config
	jsonOut   bool
}

func (o *cliOptions) bindPersistentFlags(cmd *cobra.Command) {
	apiclient.AddClientFlags(cmd.PersistentFlags(), &o.clientCfg)
	cmd.PersistentFlags().BoolVar(&o.jsonOut, "json", false, "Print raw JSON response")
}

func (o *cliOptions) client() (*apiclient.Client, error) {
	return apiclient.New(o.clientCfg)
}

// messageList reads an answer that is a JSON array of messages.
type messageList[M proto.Message] []M

func (l *messageList[M]) UnmarshalJSON(data []byte) error {
	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}
	*l = make(messageList[M], len(items))
	for i, item := range items {
		var none M
		m := none.ProtoReflect().New().Interface().(M)
		if err := wire.Unmarshal(item, m); err != nil {
			return err
		}
		(*l)[i] = m
	}
	return nil
}

func writeJSONBytes(w io.Writer, raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, trimmed, "", "  "); err != nil {
		_, werr := fmt.Fprintln(w, string(trimmed))
		return werr
	}
	pretty.WriteByte('\n')
	_, err := w.Write(pretty.Bytes())
	return err
}

func newTabWriter(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
}

func parsePositiveNumber(raw, label string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid %s %q: expected positive integer", label, raw)
	}
	return n, nil
}

func readBody(body, bodyFile string, stdin io.Reader) (string, error) {
	if body != "" && bodyFile != "" {
		return "", fmt.Errorf("specify at most one of --body or --body-file")
	}
	if bodyFile == "" {
		return body, nil
	}
	var (
		data []byte
		err  error
	)
	if bodyFile == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(bodyFile)
	}
	if err != nil {
		return "", fmt.Errorf("read body file %s: %w", bodyFile, err)
	}
	return string(data), nil
}

func oneLine(s string, maxLen int) string {
	line := strings.TrimSpace(strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")[0])
	if maxLen > 3 && len(line) > maxLen {
		return line[:maxLen-3] + "..."
	}
	return line
}

// setQuery sets a query parameter unless its value is empty.
func setQuery(q url.Values, key, value string) {
	if value != "" {
		q.Set(key, value)
	}
}

// setPageQuery sets page and limit if their flags were given.
func setPageQuery(c *cobra.Command, q url.Values, page, limit int) error {
	for _, f := range []struct {
		name  string
		value int
	}{{"page", page}, {"limit", limit}} {
		if !c.Flags().Changed(f.name) {
			continue
		}
		if f.value < 1 {
			return fmt.Errorf("--%s must be a positive integer", f.name)
		}
		q.Set(f.name, strconv.Itoa(f.value))
	}
	return nil
}

func withQuery(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}
