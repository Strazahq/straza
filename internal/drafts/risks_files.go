package drafts

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/strazahq/straza/internal/filesend"
)

// RestFile is one argument of a rest tool that takes a file: where it
// stands, such as body.pictures[].data, the types the document allows, and
// the largest file in bytes.
type RestFile struct {
	Field    string
	Types    []string
	MaxBytes int64
}

// fileRisks answers the two risks of the files that the tools of a rest
// server send. server.sends-files is one line about every tool that takes a
// file and is new or took none, because it is a way for data to leave the
// agent's machine. Its rows say which types and how large. server.files-wider
// is a tool that took files and now takes larger ones, of more types or in
// more arguments, or sends them to more hosts, one line each for the first
// maxToolLines and then how many more. A tool that sent its files to the API
// and now sends them to an address, or the other way round, is a new way.
func fileRisks(name string, live, next App) []Finding {
	was := make(map[string]RestTool, len(live.Tools))
	for _, t := range live.Tools {
		was[t.Name] = t
	}
	object := "App/" + name
	var sends []RestTool
	var wider []Finding
	for _, t := range next.Tools {
		if len(t.Files) == 0 {
			continue
		}
		old := was[t.Name]
		if len(old.Files) == 0 || (len(old.Hosts) == 0) != (len(t.Hosts) == 0) {
			sends = append(sends, t)
			continue
		}
		s := widerFiles(t.Name, name, old.Files, t.Files)
		if hosts := newHosts(old.Hosts, t.Hosts); len(hosts) > 0 {
			s = strings.TrimSpace(fmt.Sprintf("The tool %s of %s now sends files to %s too. ", t.Name, name, filesend.HostWords(hosts)) + s)
		}
		if s != "" {
			wider = append(wider, risk(codeFilesWider, object, "", s, sendWords(old), sendWords(t)))
		}
	}
	if more := len(wider) - maxToolLines; more > 0 {
		say := fmt.Sprintf("%d more tools of %s take more files than today.", more, name)
		if more == 1 {
			say = fmt.Sprintf("1 more tool of %s takes more files than today.", name)
		}
		wider = append(wider[:maxToolLines], risk(codeFilesWider, object, "", say, "", ""))
	}
	for i := range wider {
		wider[i].Lines = []string{wider[i].Sentence}
	}
	if len(sends) == 0 {
		return wider
	}
	return append([]Finding{sendsFiles(object, normHost(next.URL), sends)}, wider...)
}

// sendsFiles is the server.sends-files line of tools, which send files to host,
// where the API answers, or to an address at the hosts of their own, with a
// sentence for each target. Its after words name each tool with its types, its
// limit and its hosts, so the line's key covers all that a publisher confirms.
func sendsFiles(object, host string, tools []RestTool) Finding {
	after := make([]string, len(tools))
	var targets []string
	by := map[string][]RestTool{}
	f := risk(codeSendsFiles, object, "", "", "", "")
	for i, t := range tools {
		after[i] = sendWords(t)
		target := filesend.HostWords(sortedCopy(t.Hosts))
		if by[target] == nil {
			targets = append(targets, target)
		}
		by[target] = append(by[target], t)
		for j, file := range t.Files {
			same := func(o RestFile) bool { return o.MaxBytes == file.MaxBytes && slices.Equal(o.Types, file.Types) }
			if !slices.ContainsFunc(t.Files[:j], same) {
				f.Files = append(f.Files, FileRow{Tool: t.Name, Types: file.Types, MaxBytes: file.MaxBytes})
			}
		}
	}
	lines := make([]string, len(targets))
	for i, target := range targets {
		lines[i] = visible(sendsTo(host, target, by[target]))
	}
	if len(lines) > 1 {
		f.Lines = lines
	}
	f.Sentence, f.After, f.Note = strings.Join(lines, " "), strings.Join(after, "; "), uncheckedWords(tools)
	return f
}

// sendsTo says where the files of tools go: to host, or to an address at the
// hosts that target names in words.
func sendsTo(host, target string, tools []RestTool) string {
	switch one := len(tools) == 1; {
	case target == "" && one:
		return fmt.Sprintf("The tool %s sends files from the agent's machine to %s.", tools[0].Name, host)
	case target == "":
		return fmt.Sprintf("%d tools send files from the agent's machine to %s.", len(tools), host)
	case one:
		return fmt.Sprintf("The tool %s sends files from the agent's machine to an upload address at %s. Straza takes only an address that %s answered, and sends no credential there.",
			tools[0].Name, target, sourceWords(tools[0].From, func(s RestSource) string { return s.Tool }))
	}
	return fmt.Sprintf("%d tools send files from the agent's machine to upload addresses at %s. Straza takes only addresses that other tools of this server answered, and sends no credential there.",
		len(tools), target)
}

// sendWords spells what the tool t sends: its name, the types and the limit of
// its files, and for an address the hosts and the tools that hand it out.
func sendWords(t RestTool) string {
	words := t.Name + " " + fileWords(t.Files)
	if len(t.Hosts) > 0 {
		words += " to " + strings.Join(sortedCopy(t.Hosts), ", ") + " from " + sourceWords(t.From, func(s RestSource) string { return s.Tool + " (" + fieldWord(s.Place) + ")" })
	}
	return words
}

// sourceWords lists the tools that hand out an address, each as one writes it.
func sourceWords(from []RestSource, one func(RestSource) string) string {
	words := make([]string, len(from))
	for i, s := range from {
		words[i] = one(s)
	}
	return filesend.OrWords(words)
}

// newHosts answers the hosts of next that no host of old covers, sorted.
func newHosts(old, next []string) []string {
	return slices.DeleteFunc(sortedCopy(next), func(h string) bool { return filesend.TakesHost(old, h) })
}

// uncheckedWords says once for the tools of the list what Straza does not
// check of their files, "" when it knows every type by its bytes. Of a text
// type Straza checks only that the file is a text, so any text file passes
// for it. A tool that takes every type counts for that alone.
func uncheckedWords(tools []RestTool) string {
	var every, text string
	for _, t := range tools {
		if slices.ContainsFunc(t.Files, func(f RestFile) bool { return slices.Contains(f.Types, "*/*") }) {
			every = "Straza does not check what a file is where a tool takes every type."
			continue
		}
		for _, f := range t.Files {
			if i := slices.IndexFunc(f.Types, filesend.IsText); i >= 0 && text == "" {
				text = "Where a tool takes a text type such as " + f.Types[i] + ", Straza checks only that the file is a text."
			}
		}
	}
	return strings.TrimSpace(every + " " + text)
}

// widerFiles says what the files next of a tool take beyond its files old,
// or "" when they take no more: a type that old does not take, a larger file
// or a file in another argument. It names what is new and nothing that stays,
// because the before and after words hold both sides whole.
func widerFiles(tool, server string, old, next []RestFile) string {
	var out []string
	say := func(format string, args ...any) {
		s := fmt.Sprintf("The tool %s of %s "+format+".", append([]any{tool, server}, args...)...)
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, f := range next {
		i := slices.IndexFunc(old, func(o RestFile) bool { return o.Field == f.Field })
		if i < 0 {
			say("takes a file in one more argument, %s", fieldWord(strings.TrimPrefix(f.Field, "body.")))
			continue
		}
		var types []string
		for _, t := range f.Types {
			if w := filesend.TypeWords([]string{t}); !takesType(old[i].Types, t) && !slices.Contains(types, w) {
				types = append(types, w)
			}
		}
		if slices.Contains(f.Types, "*/*") && len(types) > 0 {
			say("now takes every type, so Straza does not check what a file is")
		} else if len(types) > 0 {
			say("also takes %s", listWords(types, "and"))
		}
		if f.MaxBytes > old[i].MaxBytes {
			to, from := filesend.LimitWords(f.MaxBytes), filesend.LimitWords(old[i].MaxBytes)
			if to == from {
				to, from = strconv.FormatInt(f.MaxBytes, 10)+" bytes", strconv.FormatInt(old[i].MaxBytes, 10)+" bytes"
			}
			say("takes files up to %s, up from %s", to, from)
		}
	}
	return strings.Join(out, " ")
}

// takesType reports whether a mark that allows types takes every file that
// one allowing the type typ takes.
func takesType(types []string, typ string) bool {
	return slices.Contains(types, typ) || slices.Contains(types, "*/*") ||
		slices.ContainsFunc(types, func(t string) bool { return filesend.Covers(t, typ) })
}

// fieldWord answers the place of an argument for a sentence: as it is when
// it is 1 to 64 printable ASCII characters without a space or a quote, and
// quoted otherwise. Of a longer one it keeps the last 61 bytes, where the
// argument's own name stands. The document names the argument, so a name
// must not read as a sentence.
func fieldWord(field string) string {
	if field != "" && len(field) <= 64 && !strings.ContainsFunc(field, func(r rune) bool { return r <= ' ' || r > '~' || r == '"' }) {
		return field
	}
	if len(field) <= 64 {
		return strconv.Quote(field)
	}
	cut := len(field) - 61
	for cut < len(field) && !utf8.RuneStart(field[cut]) {
		cut++
	}
	return "..." + strconv.Quote(field[cut:])
}

// fileWords spells the files of a tool: the types of each and its limit.
func fileWords(files []RestFile) string {
	words := make([]string, len(files))
	for i, f := range files {
		words[i] = strings.Join(f.Types, ", ") + " up to " + filesend.LimitWords(f.MaxBytes)
	}
	return strings.Join(words, " and ")
}
