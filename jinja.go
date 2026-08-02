package cc2butane

import (
	"fmt"
	"strings"
)

// JinjaHeader is the prefix cloud-init uses to mark user data as a Jinja
// template. cloud-init a819f4a2, cloudinit/handlers/jinja_template.py:37
// declares exactly one prefix: "## template: jinja".
//
// CAPI always emits it: bootstrap/kubeadm/pkg/cloudinit/cloudinit.go:35 sets
// cloudConfigHeader to "## template: jinja\n#cloud-config\n".
const JinjaHeader = "## template: jinja"

// jinjaDelims are the opening delimiters of the three Jinja construct types.
var jinjaDelims = []struct {
	open, close, kind string
}{
	{"{{", "}}", "expression"},
	{"{%", "%}", "statement"},
	{"{#", "#}", "comment"},
}

// StripJinja removes a leading "## template: jinja" header if present and
// returns the remaining body.
//
// If the header was present, the body is scanned for live Jinja constructs and
// an error naming the construct and its location is returned if any are found.
// This transpiler renders nothing, so a surviving construct would be copied
// verbatim into an Ignition config and never expanded.
//
// If the header is absent the body is not scanned at all: without the header
// cloud-init does not treat "{{" as special either, so neither should we.
func StripJinja(src string) (body string, hadHeader bool, err error) {
	body = src
	trimmed := strings.TrimLeft(src, " \t")
	if !strings.HasPrefix(trimmed, JinjaHeader) {
		return body, false, nil
	}

	// Drop the header line only.
	idx := strings.IndexByte(src, '\n')
	if idx < 0 {
		body = ""
	} else {
		body = src[idx+1:]
	}
	if err := scanJinja(body); err != nil {
		return "", true, err
	}
	return body, true, nil
}

// scanJinja reports the first live Jinja construct in body.
func scanJinja(body string) error {
	for i, line := range strings.Split(body, "\n") {
		for _, d := range jinjaDelims {
			col := strings.Index(line, d.open)
			if col < 0 {
				continue
			}
			snippet := line[col:]
			if end := strings.Index(snippet, d.close); end >= 0 {
				snippet = snippet[:end+len(d.close)]
			}
			if len(snippet) > 60 {
				snippet = snippet[:60] + "..."
			}
			// Line numbers are relative to the body, i.e. the line after the
			// jinja header, which is how the caller sees the document.
			return fmt.Errorf(
				"unsupported Jinja %s %q at body line %d, column %d: this transpiler does not render templates, and cloud-init's instance-data variables have no Ignition equivalent",
				d.kind, snippet, i+1, col+1)
		}
	}
	return nil
}
