package fake

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/workflowformat/formattest"
)

func TestConformance(t *testing.T) {
	type files = []domain.WorkflowFile
	one := func(content string, line, column int) formattest.Broken {
		return formattest.Broken{
			Files: files{formattest.File("ci.pipeline", content)},
			At:    formattest.At{Path: "ci.pipeline", Line: line, Column: column},
		}
	}
	formattest.Run(t, formattest.Harness{
		Format: Format{},
		Valid: files{
			formattest.File("OWNERS", "* @someone in the team\n"),
			formattest.File("ci.pipeline", "on push main\non manual\n\njob build\n  runner linux\n  uses ./tool.action\njob test build\n  run make test\n"),
			formattest.File("tool.action", "echo the tool\n"),
		},
		NeedsCycle: one("on manual\njob a b\njob b a\n", 2, 1),
		CallCycle: formattest.Broken{
			Files: files{formattest.File("a.pipeline", "job a\n call b.pipeline\n"), formattest.File("b.pipeline", "job b\n call a.pipeline\n")},
			At:    formattest.At{Path: "a.pipeline", Line: 2, Column: 2},
		},
		Expansion:         one("job a\n run x\n repeat 1000\n repeat 1000\n", 4, 2),
		ExternalReference: one("job a\n uses other/tool\n", 2, 2),
		MissingReference:  one("job a\n uses ./gone.action\n", 2, 2),
		UnsupportedRunner: one("job a\n runner macos\n", 2, 2),
		UnknownKey:        one("job a\n colour red\n", 2, 2),
		Malformed:         one("job\n", 1, 1),
		UnknownNeed:       one("job a b\n", 1, 1),
		UnsupportedMode: formattest.Broken{
			Files: files{{Path: "ci.pipeline", Mode: domain.GitModeSymlink, Raw: []byte("elsewhere")}},
			At:    formattest.At{Path: "ci.pipeline"},
		},
	})
}
