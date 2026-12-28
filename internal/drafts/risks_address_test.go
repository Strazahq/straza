package drafts

import (
	"reflect"
	"strings"
	"testing"
)

// uploadTool answers a tool that sends one picture to an address at hosts that
// one of from answered, each a tool or a tool and a place behind a space. The
// place of a tool alone is url.
func uploadTool(name string, hosts, from []string) RestTool {
	tool := restTool(name, "write", "PUT an address at "+strings.Join(hosts, ", "), "")
	tool.Hosts = hosts
	for _, f := range from {
		source, place, given := strings.Cut(f, " ")
		if !given {
			place = "url"
		}
		tool.From = append(tool.From, RestSource{Tool: source, Place: place})
	}
	tool.Files = []RestFile{{Field: "body", Types: []string{"image/png"}, MaxBytes: 5_000_000}}
	return tool
}

// TestAddressRisks pins the two risks of files for a tool that sends to an
// address which the API handed out: where the files go is the hosts of the
// document and not the API, one sentence for each target, and a tool that gains
// a host says so. A host that goes away, or that another entry covers, raises
// nothing.
func TestAddressRisks(t *testing.T) {
	t.Parallel()
	server := func(tools ...RestTool) App { return restApp(petBase, "", "", tools...) }
	apple, reserve := []string{"*.blob.example"}, []string{"reserve"}
	toAPI := restTool("upload", "write", "POST /pictures", "")
	toAPI.Files = uploadTool("", nil, nil).Files
	const (
		one   = "The tool send sends files from the agent's machine to an upload address at any host below blob.example. Straza takes only an address that reserve answered, and sends no credential there."
		after = "send image/png up to 5 MB to *.blob.example from reserve (url)"
		wider = "server.files-wider App/pics (tick) The tool send of pics now sends files to "
		had   = " | send image/png up to 5 MB to *.blob.example from reserve (url) | send image/png up to 5 MB to "
	)
	for _, tc := range []struct {
		name string
		live *App
		next App
		want []string
	}{
		{"one tool", nil, server(uploadTool("send", apple, reserve)), []string{"server.sends-files App/pics (tick) " + one + " | - | " + after}},
		{"a source more", nil, server(uploadTool("send", []string{"b.example", "*.blob.example"}, []string{"attach", "reserve"})), []string{
			"server.sends-files App/pics (tick) The tool send sends files from the agent's machine to an upload address at any host below blob.example or b.example. Straza takes only an address that attach or reserve answered, and sends no credential there. | - | send image/png up to 5 MB to *.blob.example, b.example from attach (url) or reserve (url)"}},
		{"two tools at the same hosts, in another order", nil, server(uploadTool("send", []string{"a.example", "b.example"}, reserve), uploadTool("send_big", []string{"b.example", "a.example"}, []string{"attach"})), []string{
			"server.sends-files App/pics (tick) 2 tools send files from the agent's machine to upload addresses at a.example or b.example. Straza takes only addresses that other tools of this server answered, and sends no credential there. | - | send image/png up to 5 MB to a.example, b.example from reserve (url); send_big image/png up to 5 MB to a.example, b.example from attach (url)"}},
		{"three targets", nil, server(uploadTool("send", apple, reserve), toAPI, uploadTool("attach", []string{"a.example"}, reserve)), []string{
			"server.sends-files App/pics (tick) " + one + " The tool upload sends files from the agent's machine to api.petstore.example." +
				" The tool attach sends files from the agent's machine to an upload address at a.example. Straza takes only an address that reserve answered, and sends no credential there. | - | attach image/png up to 5 MB to a.example from reserve (url); " + after + "; upload image/png up to 5 MB"}},
		{"a tool that sent to the API before", ptr(server(func() RestTool { t := toAPI; t.Name = "send"; return t }())), server(uploadTool("send", apple, reserve)), []string{
			"server.sends-files App/pics (tick) " + one + " | - | " + after}},
		{"a tool that sends to the API now", ptr(server(uploadTool("upload", apple, reserve))), server(toAPI), []string{
			"server.sends-files App/pics (tick) The tool upload sends files from the agent's machine to api.petstore.example. | - | upload image/png up to 5 MB"}},
		{"a host more", ptr(server(uploadTool("send", apple, reserve))), server(uploadTool("send", []string{"*.blob.example", "b.example"}, reserve)), []string{
			wider + "b.example too." + had + "*.blob.example, b.example from reserve (url)"}},
		{"a wildcard over a name", ptr(server(uploadTool("send", apple, reserve))), server(uploadTool("send", []string{"*.example.net", "a.example", "x.blob.example"}, reserve)), []string{
			wider + "any host below example.net or a.example too." + had + "*.example.net, a.example, x.blob.example from reserve (url)"}},
		{"a host more and larger files", ptr(server(uploadTool("send", apple, reserve))), server(func() RestTool {
			t := uploadTool("send", []string{"*.blob.example", "b.example"}, reserve)
			t.Files = []RestFile{{Field: "body", Types: []string{"image/png"}, MaxBytes: 6_000_000}}
			return t
		}()), []string{"server.files-wider App/pics (tick) The tool send of pics now sends files to b.example too. The tool send of pics takes files up to 6 MB, up from 5 MB." +
			" | send image/png up to 5 MB to *.blob.example from reserve (url) | send image/png up to 6 MB to *.blob.example, b.example from reserve (url)"}},
		{"a host less", ptr(server(uploadTool("send", []string{"*.blob.example", "b.example"}, reserve))), server(uploadTool("send", apple, reserve)), nil},
		{"a host that the wildcard covered", ptr(server(uploadTool("send", apple, reserve))), server(uploadTool("send", []string{"a.blob.example", "*.b.blob.example"}, reserve)), nil},
		{"the same hosts in another order", ptr(server(uploadTool("send", []string{"a.example", "b.example"}, reserve))), server(uploadTool("send", []string{"b.example", "a.example"}, reserve)), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := fileLines(tc.live, tc.next); !sameLines(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestAddressRiskLines pins the fields beside the sentence for several targets:
// a line for each, the rows of every tool, the note once, and a key that covers
// the hosts and the tools that hand out the address.
func TestAddressRiskLines(t *testing.T) {
	t.Parallel()
	line := func(tools ...RestTool) Finding {
		t.Helper()
		for _, f := range fileVerdict(nil, restApp(petBase, "", "", tools...)).Risks {
			if f.Code == codeSendsFiles {
				return f
			}
		}
		t.Fatal("no line")
		return Finding{}
	}
	a, b := uploadTool("a", []string{"a.example"}, []string{"r"}), uploadTool("b", []string{"b.example"}, []string{"r"})
	b.Files = []RestFile{{Field: "body", Types: []string{"*/*"}, MaxBytes: 5_000_000}}
	f := line(a, b)
	if len(f.Lines) != 2 || strings.Join(f.Lines, " ") != f.Sentence || f.Note != "Straza does not check what a file is where a tool takes every type." ||
		!reflect.DeepEqual(f.Files, []FileRow{{"a", []string{"image/png"}, 5_000_000}, {"b", []string{"*/*"}, 5_000_000}}) {
		t.Errorf("two targets: %+v", f)
	}
	if one := line(a); one.Lines != nil {
		t.Errorf("one target has the lines %q", one.Lines)
	}
	seen := map[string]string{}
	for name, tool := range map[string]RestTool{"the tool": a, "another host": uploadTool("a", []string{"b.example"}, []string{"r"}), "a host more": uploadTool("a", []string{"a.example", "b.example"}, []string{"r"}),
		"a wildcard": uploadTool("a", []string{"*.a.example"}, []string{"r"}), "another source": uploadTool("a", []string{"a.example"}, []string{"s"}), "another place": uploadTool("a", []string{"a.example"}, []string{"r data.url"})} {
		key := line(tool).Key()
		if other, twice := seen[key]; twice {
			t.Errorf("%s has the key of %s", name, other)
		}
		seen[key] = name
	}
}

// TestAddressSourceRisk pins the line for a tool that takes its upload address
// from another tool or another place than today: an API can echo a text of the
// agent there, so a publisher reads the new source and ticks it, and a tick for
// one source never stands for another. A source that goes away stays an ordinary
// change of the tool, and a name that reads as a sentence is quoted.
func TestAddressSourceRisk(t *testing.T) {
	t.Parallel()
	server := func(tools ...RestTool) App { return restApp(petBase, "", "", tools...) }
	send := func(from ...string) RestTool { return uploadTool("send", []string{"*.blob.example"}, from) }
	other := func(tool RestTool) RestTool { tool.Key += " another body"; return tool }
	const (
		says  = "server.tool-changed App/pics (tick) The tool send of pics now takes its upload address from the answer of "
		words = "send image/png up to 5 MB to *.blob.example from "
		had   = " | " + words + "reserve (data.url) | "
		holds = "The tool send of pics keeps its name and changes what its arguments may hold."
		at    = "send PUT an address at *.blob.example"
	)
	toAPI := restTool("send", "write", "POST /pictures", "")
	toAPI.Files = send().Files
	for _, tc := range []struct {
		name string
		live RestTool
		next RestTool
		want []string
	}{
		{"another tool", send("reserve data.url"), send("comment_add data.text"), []string{says + "comment_add, at data.text." + had + words + "comment_add (data.text)"}},
		{"another place", send("reserve data.url"), send("reserve data.name"), []string{says + "reserve, at data.name." + had + words + "reserve (data.name)"}},
		{"a tool more", send("reserve data.url"), send("attach []", "reserve data.url"), []string{
			says + "attach, at [] or reserve, at data.url." + had + words + "attach ([]) or reserve (data.url)"}},
		{"three tools", send("reserve data.url"), send("a u", "b u", "c u"), []string{says + "a, at u, b, at u or c, at u." + had + words + "a (u), b (u) or c (u)"}},
		{"a place that reads as a sentence", send("reserve data.url"), send("reserve url, checked"), []string{
			says + `reserve, at "url, checked".` + had + words + `reserve ("url, checked")`}},
		{"a tool less", send("attach u", "reserve data.url"), send("reserve data.url"), []string{
			"server.tool-changed App/pics (tick) " + holds + " | " + words + "attach (u) or reserve (data.url) | " + words + "reserve (data.url)"}},
		{"another tool and another body", send("reserve data.url"), other(send("comment_add data.text")), []string{
			says + "comment_add, at data.text. " + holds + " | " + at + "; " + words + "reserve (data.url) | " + at + "; " + words + "comment_add (data.text)"}},
		{"an address since this draft", toAPI, send("reserve data.url"), []string{
			"server.tool-changed App/pics (tick) The tool send of pics keeps its name and changes its request from POST /pictures to PUT an address at *.blob.example. | send POST /pictures | " + at}},
		{"the same", send("reserve data.url"), send("reserve data.url"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			live := server(tc.live)
			if got := only(riskLines(fileVerdict(&live, server(tc.next)).Risks), codeToolChanged); !sameLines(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
	keys := map[string]string{}
	for _, from := range []string{"reserve_big data.url", "comment_add data.url", "comment_add data.text"} {
		live := server(send("reserve data.url"))
		for _, f := range fileVerdict(&live, server(send(from))).Risks {
			if other, twice := keys[f.Key()]; twice {
				t.Errorf("the line for %s has the key of the one for %s", from, other)
			}
			keys[f.Key()] = from
		}
	}
	if len(keys) != 3 {
		t.Errorf("three changes have %d lines", len(keys))
	}
}
