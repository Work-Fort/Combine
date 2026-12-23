package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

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

// wireInt is a 64-bit integer of an answer. The Proto form of the repository
// API writes it as a string, other routes and older servers as a number.
type wireInt int64

func (n *wireInt) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	text := string(data)
	if data[0] == '"' {
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
	}
	v, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid integer %s", data)
	}
	*n = wireInt(v)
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
