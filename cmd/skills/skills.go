package skills

import (
	"embed"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

//go:embed content/*.md
var skillFS embed.FS

// Skill describes an embedded Combine agent skill document.
type Skill struct {
	Name        string
	Description string
	Content     string
}

var catalog = loadCatalog()

func loadCatalog() []Skill {
	entries, err := skillFS.ReadDir("content")
	if err != nil {
		panic(fmt.Sprintf("read embedded skills: %v", err))
	}
	items := make([]Skill, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		raw, err := skillFS.ReadFile("content/" + entry.Name())
		if err != nil {
			panic(fmt.Sprintf("read embedded skill %s: %v", entry.Name(), err))
		}
		content := string(raw)
		name, desc := parseFrontmatter(content)
		if name == "" {
			name = strings.TrimSuffix(entry.Name(), ".md")
		}
		items = append(items, Skill{
			Name:        name,
			Description: desc,
			Content:     content,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].Name < items[j].Name
	})
	return items
}

func parseFrontmatter(md string) (name, description string) {
	if !strings.HasPrefix(md, "---\n") {
		return "", ""
	}
	rest := strings.TrimPrefix(md, "---\n")
	end := strings.Index(rest, "\n---\n")
	if end < 0 {
		return "", ""
	}
	for _, line := range strings.Split(rest[:end], "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val := strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "name":
			name = val
		case "description":
			description = val
		}
	}
	return name, description
}

// NewCmd returns the `combine skills` command.
func NewCmd() *cobra.Command {
	skillsCmd := &cobra.Command{
		Use:   "skills",
		Short: "Inspect embedded Combine skills for agents and operators",
		Long:  "Prints embedded documentation skills explaining Combine's Bash-first CLI, PR/merge workflow, and authentication/policy setup.",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "One line per skill: name and description",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			for _, sk := range catalog {
				_, err := fmt.Fprintf(c.OutOrStdout(), "%s\t%s\n", sk.Name, sk.Description)
				if err != nil {
					return err
				}
			}
			return nil
		},
	}

	showCmd := &cobra.Command{
		Use:   "show <name>",
		Short: "Print an embedded skill markdown document",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			target := strings.TrimSpace(args[0])
			for _, sk := range catalog {
				if sk.Name == target {
					_, err := fmt.Fprint(c.OutOrStdout(), sk.Content)
					return err
				}
			}
			names := make([]string, 0, len(catalog))
			for _, sk := range catalog {
				names = append(names, sk.Name)
			}
			return fmt.Errorf("unknown skill %q (available: %s)", target, strings.Join(names, ", "))
		},
	}

	skillsCmd.AddCommand(listCmd, showCmd)
	return skillsCmd
}
