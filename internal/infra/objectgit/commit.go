package objectgit

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/ianaindex"

	"github.com/Work-Fort/Combine/internal/domain"
)

// node is what walking through the history needs of a commit.
type node struct {
	id, tree OID
	parents  []OID
	time     int64 // when it was committed
}

// node returns a commit. It fails with a wrongType if the ID is of something else.
func (o *objects) node(id OID) (*node, error) {
	if n, ok := o.nodes[id]; ok {
		return n, nil
	}
	data, err := o.read(id, Commit)
	if err != nil {
		return nil, err
	}
	defer o.done(data)
	n := &node{id: id}
	first := true
	err = links(Commit, data, func(link OID) error {
		if first {
			n.tree, first = link, false
		} else {
			n.parents = append(n.parents, link)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", id, err)
	}
	head, _, _ := bytes.Cut(data, []byte("\n\n"))
	if _, line, ok := bytes.Cut(head, []byte("\ncommitter ")); ok {
		line, _, _ = bytes.Cut(line, []byte("\n"))
		// Git takes a time that it can't read for the earliest one.
		n.time, _, _ = parseWhen(string(line))
	}
	if err := o.mem.grow(nodeMemory + int64(len(n.parents))*int64(len(id))); err != nil {
		return nil, err
	}
	o.nodes[id] = n
	return n, nil
}

// parseWhen reads the seconds and the zone at the end of "name <email> seconds zone".
func parseWhen(line string) (seconds int64, zone string, err error) {
	_, when, ok := cutLast(line, ">")
	f := strings.Fields(when)
	if !ok || len(f) == 0 {
		return 0, "", errors.New("no time")
	}
	if seconds, err = strconv.ParseInt(f[0], 10, 64); err != nil {
		return 0, "", fmt.Errorf("time: %w", err)
	}
	if len(f) > 1 {
		zone = f[1]
	}
	return seconds, zone, nil
}

func cutLast(s, sep string) (before, after string, ok bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// commitText is a commit with its words.
type commitText struct {
	tree    OID
	parents []OID
	// author is the line as it is stored.
	author, message string
	encoding        string
}

func (o *objects) commitText(id OID) (*commitText, error) {
	data, err := o.read(id, Commit)
	if err != nil {
		return nil, err
	}
	defer o.done(data)
	n, err := o.node(id)
	if err != nil {
		return nil, err
	}
	c := &commitText{tree: n.tree, parents: n.parents}
	head, message, _ := strings.Cut(string(data), "\n\n")
	c.message = message
	for line := range strings.SplitSeq(head, "\n") {
		// The further lines of a long value, such as a signature, start with a space.
		switch key, value, _ := strings.Cut(line, " "); key {
		case "author":
			c.author = value
		case "encoding":
			c.encoding = value
		}
	}
	return c, nil
}

// toUTF8 converts the words if the commit says that they are in another encoding, as Git
// does when it shows them.
func (c *commitText) toUTF8() {
	if c.encoding == "" || strings.EqualFold(c.encoding, "utf-8") || strings.EqualFold(c.encoding, "utf8") {
		return
	}
	enc, err := ianaindex.IANA.Encoding(c.encoding)
	if err != nil || enc == nil {
		return
	}
	author, err1 := enc.NewDecoder().String(c.author)
	message, err2 := enc.NewDecoder().String(c.message)
	if err1 == nil && err2 == nil {
		c.author, c.message, c.encoding = author, message, ""
	}
}

// authorParts returns who wrote a commit, and when, in the zone of the author.
func (c *commitText) authorParts() (name, email string, at time.Time, err error) {
	name, rest, ok := strings.Cut(c.author, "<")
	email, _, ok2 := strings.Cut(rest, ">")
	if !ok || !ok2 {
		return "", "", at, errors.New("no email address")
	}
	seconds, zone, err := parseWhen(c.author)
	if err != nil {
		return "", "", at, err
	}
	at = time.Unix(seconds, 0).UTC()
	if z, err := strconv.Atoi(zone); err == nil && len(zone) == 5 && z != 0 {
		at = at.In(time.FixedZone("", (z/100*60+z%100)*60))
	}
	return strings.TrimSuffix(name, " "), email, at, nil
}

// commitInfo returns a commit for display.
func (o *objects) commitInfo(id OID) (domain.CommitInfo, error) {
	c, err := o.commitText(id)
	if err != nil {
		return domain.CommitInfo{}, err
	}
	c.toUTF8()
	short, err := o.shortID(id)
	if err != nil {
		return domain.CommitInfo{}, err
	}
	out := domain.CommitInfo{SHA: id.String(), ShortSHA: short, Message: strings.TrimRight(c.message, "\n"), Parents: idStrings(c.parents)}
	// A commit that says it strangely is still listed.
	out.Author, out.AuthorEmail, out.Date, _ = c.authorParts()
	return out, nil
}

func idStrings(ids []OID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

// combineIdentity is who merges.
func combineIdentity(now time.Time) string {
	return fmt.Sprintf("Combine <combine@localhost> %d %s", now.Unix(), now.Format("-0700"))
}

// addCommit makes a commit like git commit-tree does.
func (o *objects) addCommit(tree OID, parents []OID, author, committer, message string) (OID, error) {
	if strings.Contains(message, "\x00") {
		return OID{}, errors.New("a NUL byte in the message of a commit")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "tree %s\n", tree)
	seen := map[OID]bool{}
	for _, p := range parents {
		if !seen[p] {
			fmt.Fprintf(&b, "parent %s\n", p)
		}
		seen[p] = true
	}
	fmt.Fprintf(&b, "author %s\ncommitter %s\n\n%s", author, committer, message)
	return o.add(Commit, []byte(latin1ToUTF8(b.String())))
}

// latin1ToUTF8 replaces the bytes that aren't UTF-8 by the character that they are in
// Latin-1. Git does this too, as a commit without an encoding has to be UTF-8.
func latin1ToUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			r = rune(s[0])
		}
		b.WriteRune(r)
		s = s[n:]
	}
	return b.String()
}
