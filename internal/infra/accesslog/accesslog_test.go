package accesslog

import (
	"bytes"
	"strings"
	"testing"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestRecord(t *testing.T) {
	var out bytes.Buffer
	logger := log.New(&out)
	record := func(e *Entry, result Result) string {
		out.Reset()
		e.Record(logger, result)
		return out.String()
	}

	before := testutil.ToFloat64(refusedObjects.WithLabelValues(string(Invalid)))
	e := &Entry{Transport: SSH, Operation: TransferDownload, Repo: "app\nrepo=other", User: "ada"}
	for range maxRefusedIDs + 5 {
		e.AddObjects(1)
		e.RefuseObject("x\ny"+strings.Repeat("z", 1000), Invalid)
	}
	line := record(e, OK)
	if strings.Count(line, "\n") != 1 || len(line) > (maxRefusedIDs+2)*(maxValue+10) {
		t.Errorf("values from the client break the line: %q", line)
	}
	if !strings.Contains(line, "result=refused") || !strings.Contains(line, "objects=25 refused=25") {
		t.Errorf("all objects refused: %q", line)
	}
	if got := testutil.ToFloat64(refusedObjects.WithLabelValues(string(Invalid))) - before; got != maxRefusedIDs+5 {
		t.Errorf("counted %v refused IDs", got)
	}

	e = &Entry{Transport: HTTP, Operation: BatchDownload}
	e.AddObjects(2)
	e.RefuseObject("a", NotFound)
	if line := record(e, OK); !strings.Contains(line, "result=ok") || !strings.Contains(line, "refused_ids=[a]") {
		t.Errorf("one of two objects refused: %q", line)
	}

	e = &Entry{Transport: HTTP, Operation: Fetch}
	e.Fail()
	if line := record(e, OK); !strings.Contains(line, "result=error") || strings.Contains(line, "objects") {
		t.Errorf("failed fetch: %q", line)
	}
	if line := record(&Entry{Transport: SSH}, OK); line != "" {
		t.Errorf("not an operation: %q", line)
	}
}
