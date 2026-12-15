package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/pflag"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/openapi"
)

// maxOpenAPIFile is the most bytes of an OpenAPI file apps import reads,
// and maxRestTools the most tools a REST API server holds.
const (
	maxOpenAPIFile = 64 << 20
	maxRestTools   = 200
)

// openapiOnly names the flags of apps import that only an OpenAPI file
// takes, in the order a run without the file is checked for them.
var openapiOnly = []string{"list", "tag", "path", "method", "base-url"}

// openapiImport holds the flags with which apps import reads an OpenAPI
// file.
type openapiImport struct {
	file, baseURL string
	list          bool
	sel           openapi.Selection
}

// addFlags adds the flags of an OpenAPI file to f.
func (o *openapiImport) addFlags(f *pflag.FlagSet) {
	f.StringVar(&o.file, "openapi", "", "convert this OpenAPI file, in JSON or YAML, instead of a registry server.json")
	f.BoolVar(&o.list, "list", false, "list the operations of the OpenAPI file and write no manifest")
	f.StringArrayVar(&o.sel.Tags, "tag", nil, "take only the operations with this tag (repeatable)")
	f.StringArrayVar(&o.sel.Paths, "path", nil, "take only the operations at this path or below it (repeatable)")
	f.StringArrayVar(&o.sel.Methods, "method", nil, "take only the operations with this HTTP method (repeatable)")
	f.StringVar(&o.baseURL, "base-url", "", "the https base address of the API, when the file names none or several")
}

// importSource answers whether apps import reads an OpenAPI file. It
// refuses a run that names both a server.json and an OpenAPI file or
// neither, --runtime with an OpenAPI file, and a flag of an OpenAPI file
// without one.
func importSource(f *pflag.FlagSet, args []string) (bool, error) {
	oa := f.Changed("openapi")
	switch {
	case oa && len(args) > 0:
		return false, errors.New("pass a registry server.json, or an OpenAPI file with --openapi, and not both")
	case !oa && len(args) == 0:
		return false, errors.New("pass a registry server.json, or an OpenAPI file with --openapi")
	case oa && f.Changed("runtime"):
		return false, errors.New("--runtime is for a registry record. An OpenAPI file always gives a REST API server")
	}
	for _, name := range openapiOnly {
		if !oa && f.Changed(name) {
			return false, fmt.Errorf("%s is for an OpenAPI file. Pass the file with --openapi", "--"+name)
		}
	}
	return oa, nil
}

// run reads the OpenAPI file under the server name, or the name its title
// gives when name is "". With --list it writes the table of the selected
// operations to w. Otherwise it writes the App manifest of the selected
// tools to w, or to the file out at mode 0600 and a line naming it to w,
// then openapi.StoppedEarly to errw when the read stopped before the end
// of the file. Nothing is sent anywhere.
func (o *openapiImport) run(w, errw io.Writer, name, out string) error {
	raw, err := readOpenAPIFile(o.file)
	if err != nil {
		return err
	}
	d, err := openapi.Read(raw, openapi.LocalLimits, name)
	if err != nil {
		return err
	}
	tools, left := d.Select(o.sel)
	if o.list {
		return listOperations(w, tools, left, d.Incomplete)
	}
	if err := o.countRefusal(len(tools)); err != nil {
		return err
	}
	doc, err := d.Manifest(tools, left, o.baseURL)
	if err != nil {
		return manifestRefusal(err)
	}
	if out == "" {
		_, err = w.Write(doc)
		return err
	}
	if err := os.WriteFile(out, doc, 0o600); err != nil { // #nosec G703 -- user-supplied -o is the feature
		return err
	}
	if _, err = fmt.Fprintf(w, "wrote %s (server %q, %d tools, %d operations left out). Review it, then hand it in with strazactl drafts create -f %s.\n",
		out, d.Name, len(tools), len(left), out); err != nil || !d.Incomplete {
		return err
	}
	_, err = fmt.Fprintln(errw, openapi.StoppedEarly)
	return err
}

// readOpenAPIFile reads the file at path, and refuses one over
// maxOpenAPIFile before it reads it. A file that is not regular, such as a
// pipe, shows no size, so its read stops one byte past the limit.
func readOpenAPIFile(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- user-supplied path is the feature
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Size() > maxOpenAPIFile {
		return nil, fileTooLarge(path, fi.Size())
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxOpenAPIFile+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxOpenAPIFile {
		return nil, fileTooLarge(path, int64(len(raw)))
	}
	return raw, nil
}

// fileTooLarge refuses the OpenAPI file at path, of size bytes.
func fileTooLarge(path string, size int64) error {
	return fmt.Errorf("%s is %s, and strazactl reads an OpenAPI file of at most 64 MiB", path, manager.SizeWords(size))
}

// countRefusal refuses n selected tools when there are none or more than
// a REST API server holds, and answers nil otherwise.
func (o *openapiImport) countRefusal(n int) error {
	switch {
	case n == 0:
		return errors.New("no operation of the file matches. Run the command with --list to see what the file holds")
	case n <= maxRestTools:
		return nil
	case len(o.sel.Tags)+len(o.sel.Paths)+len(o.sel.Methods) > 0:
		return fmt.Errorf("the selection holds %s operations that can be tools, and a REST API server may hold at most 200. Narrow it with --tag, --path or --method", thousands(n))
	}
	return fmt.Errorf("the file holds %s operations that can be tools, and a REST API server may hold at most 200. Pick some with --tag, --path or --method. Run the command with --list to see them all", thousands(n))
}

// manifestRefusal words a refusal of Manifest with the flag that answers
// it: --base-url for a missing base address, with the addresses the file
// names when it names several, and --name for a missing name. Any other
// refusal is answered as it is. Each can quote the file, so termText
// writes it.
func manifestRefusal(err error) error {
	var noBase *openapi.NoBaseURLError
	var noName *openapi.NoNameError
	msg := err.Error()
	switch {
	case errors.As(err, &noBase):
		msg += ". Pass one with --base-url."
		if len(noBase.Servers) > 1 {
			msg += " The file names: " + strings.Join(noBase.Servers, ", ")
		}
	case errors.As(err, &noName):
		msg += ". Pass one with --name."
	}
	return errors.New(termText(msg))
}

// listOperations writes a row for each tool and each left-out operation,
// then the line that counts them, and the line that says the reader
// stopped when incomplete holds. termText writes each cell that comes from
// the file, so the file cannot drive the terminal.
func listOperations(w io.Writer, tools []openapi.Tool, left []openapi.LeftOut, incomplete bool) error {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "METHOD\tPATH\tTOOL\tACCESS\tTAGS")
	for _, t := range tools {
		r := t.Rest
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Request.Method, termText(r.Request.Path), termText(r.Name), r.Access, termText(joinOrDash(t.Tags)))
	}
	for _, l := range left {
		method := l.Method
		if method == "" {
			method = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", termText(method), termText(l.Path), termText(l.Reason))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "%d operations can be tools, and %d are left out.\n", len(tools), len(left)); err != nil || !incomplete {
		return err
	}
	_, err := fmt.Fprintln(w, "The reader stopped before the end of the file, so later operations are not listed. Select fewer with --tag, --path or --method on a smaller file.")
	return err
}

// thousands writes n with a comma between each group of three digits.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
