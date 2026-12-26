package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/zalando/go-keyring"
)

type options struct {
	out, errOut io.Writer
	profile     string
	server      string
	store       string
	json        bool
}

func newCommand(o *options) *cobra.Command {
	root := &cobra.Command{
		Use: "ningbook-cli", Short: "Read and write your authorized NingBook notes, diaries and independent tasks",
		Version: version, SilenceErrors: true, SilenceUsage: true,
	}
	root.SetOut(o.out)
	root.SetErr(o.errOut)
	root.CompletionOptions.DisableDefaultCmd = true
	flags := root.PersistentFlags()
	flags.StringVar(&o.profile, "profile", "default", "Local authorization profile")
	flags.StringVar(&o.server, "server", "", "NingBook server origin for a new profile")
	flags.StringVar(&o.store, "credential-store", "", "Credential store for a new profile (keyring or file)")
	flags.BoolVar(&o.json, "json", false, "Use JSON for results and errors")
	notebooks := &cobra.Command{Use: "notebook", Short: "Authorized notebooks"}
	folders := &cobra.Command{Use: "folder", Short: "Notebook folders"}
	notes := &cobra.Command{Use: "note", Short: "Query and edit notes"}
	diaries := &cobra.Command{Use: "diary", Short: "Query and edit diaries"}
	notebooks.AddCommand(o.listCommand("list", "List authorized notebooks", "/cli/notebooks"))
	folders.AddCommand(o.listCommand("list", "List folders in a notebook", "/cli/folders"))
	notes.AddCommand(o.listCommand("list", "List notes under a parent", "/cli/notes"))
	notes.AddCommand(o.listCommand("search <text>", "Search titles and note text", "/cli/notes"), o.recordCommand("note", "/cli/notes"))
	notes.AddCommand(o.createCommand("note", "/cli/notes"), o.modifyCommand("note", "/cli/notes"))
	diaries.AddCommand(
		o.listCommand("list", "List diaries by date", "/cli/diaries"),
		o.listCommand("search <text>", "Search titles and diary text", "/cli/diaries"),
		o.recordCommand("diary", "/cli/diaries"),
		o.createCommand("diary", "/cli/diaries"),
		o.modifyCommand("diary", "/cli/diaries"),
	)
	root.AddCommand(o.taskCommand(), o.authCommands(), notebooks, folders, notes, diaries, o.doctorCommand())
	return root
}

func (o *options) selected() (*profile, error) {
	return selectProfile(o.profile, o.server, o.store)
}

func (o *options) authCommands() *cobra.Command {
	var deviceName string
	var noBrowser bool
	login := &cobra.Command{
		Use: "login", Short: "Authorize the CLI in your browser", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !cmd.Flags().Changed("device-name") {
				host, _ := os.Hostname()
				deviceName = "NingBook CLI"
				if host != "" && utf8.RuneCountInString(host) <= 80 {
					deviceName += " on " + host
				}
			}
			deviceName = strings.TrimSpace(terminalText(deviceName, false))
			if deviceName == "" || utf8.RuneCountInString(deviceName) > 100 {
				return usage("The device name must contain 1–100 characters.")
			}
			p, err := o.selected()
			if err != nil {
				return err
			}
			saved, err := p.login(cmd.Context(), o.errOut, deviceName, noBrowser)
			if err != nil {
				return err
			}
			fmt.Fprintln(o.errOut, "Authorization saved.")
			return o.showStatus(p, saved)
		},
	}
	login.Flags().StringVar(&deviceName, "device-name", "", "Name shown on the browser approval page")
	login.Flags().BoolVar(&noBrowser, "no-browser", false, "Print the verification URL and code without opening a browser")
	var grant, key string
	sshLogin := &cobra.Command{
		Use: "ssh", Short: "Connect a profile to a registered Ed25519 key", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := o.selected()
			if err != nil {
				return err
			}
			if !p.configured && o.store == "" {
				p.config.Store = "file"
			}
			saved, err := p.configureSSH(cmd.Context(), grant, key)
			if err != nil {
				return err
			}
			fmt.Fprintln(o.errOut, "SSH authorization saved.")
			return o.showStatus(p, saved)
		},
	}
	sshLogin.Flags().StringVar(&grant, "grant-id", "", "SSH authorization ID from the NingBook CLI access page")
	sshLogin.Flags().StringVar(&key, "key", "", "Ed25519 key file, or .pub file for a key in ssh-agent")
	status := &cobra.Command{
		Use: "status", Short: "Check the profile authorization with the server", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := o.selected()
			if err != nil {
				return err
			}
			var page struct {
				Permissions []string `json:"task_permissions"`
			}
			saved, err := p.get(cmd.Context(), "/cli/notebooks?limit=1", &page)
			if err != nil {
				return err
			}
			return o.showStatus(p, saved, page.Permissions...)
		},
	}
	logout := &cobra.Command{
		Use: "logout", Short: "Remove local credentials for the profile", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := o.selected()
			if err != nil {
				return err
			}
			if p.configured {
				if err := clearProfile(cmd.Context(), p); err != nil {
					return err
				}
				fmt.Fprintf(o.errOut, "Local credentials removed. Revoke the server authorization at %s/cli/.\n", p.config.Server)
			} else {
				fmt.Fprintln(o.errOut, "This profile has no saved authorization.")
			}
			if o.json {
				return o.printJSON(map[string]any{
					"profile": p.name, "local_authorization": false, "manage_url": p.config.Server + "/cli/",
				})
			}
			return nil
		},
	}
	auth := &cobra.Command{Use: "auth", Short: "Sign in and manage local credentials"}
	auth.AddCommand(login, sshLogin, status, logout)
	return auth
}

func clearProfile(ctx context.Context, p *profile) error {
	unlock, err := p.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := p.checkConfig(); err != nil {
		return err
	}
	return p.removeCredentials()
}

func (o *options) showStatus(p *profile, saved credentials, permissions ...string) error {
	method := "browser"
	if p.config.SSHGrant != "" {
		method = "ssh"
	}
	var expiration *time.Time
	expiryLabel := "until revoked"
	if !saved.GrantExpires.IsZero() {
		expiresUTC := saved.GrantExpires.UTC()
		expiration = &expiresUTC
		expiryLabel = "expires " + saved.GrantExpires.Local().Format(time.RFC3339)
	}
	if o.json {
		return o.printJSON(struct {
			Profile      string     `json:"profile"`
			Server       string     `json:"server"`
			GrantID      string     `json:"grant_id"`
			GrantExpires *time.Time `json:"grant_expires_at"`
			Scope        string     `json:"scope"`
			Method       string     `json:"method"`
			Fingerprint  string     `json:"fingerprint,omitempty"`
			Tasks        []string   `json:"task_permissions,omitempty"`
		}{p.name, p.config.Server, saved.GrantID, expiration, saved.Scope, method, p.config.SSHFingerprint, permissions})
	}
	_, err := fmt.Fprintf(o.out, "%s @ %s\nGrant %s · %s · %s · %s\n",
		p.name, p.config.Server, saved.GrantID, saved.Scope, method, expiryLabel)
	if err == nil && len(permissions) > 0 {
		_, err = fmt.Fprintln(o.out, strings.Join(permissions, ", "))
	}
	return outputError(err)
}

type entry struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	ParentID   string `json:"parent_id,omitempty"`
	NotebookID string `json:"notebook_id,omitempty"`
	Version    int    `json:"version,omitempty"`
	Format     string `json:"format,omitempty"`
	EntryDate  string `json:"entry_date,omitempty"`
	EntryTime  string `json:"entry_time,omitempty"`
	Timezone   string `json:"timezone,omitempty"`
}

type collection struct {
	Items     []listedEntry `json:"items"`
	NextAfter *string       `json:"next_after"`
}

type listedEntry struct {
	entry
	recordBody
	Snippet   string `json:"snippet,omitempty"`
	MatchedIn string `json:"matched_in,omitempty"`
}

type noteContent struct {
	entry
	recordBody
	Blocks *[]recordBlock `json:"blocks,omitempty"`
	Media  *[]attachment  `json:"media,omitempty"`
}

type recordBlock struct {
	Index    int    `json:"index"`
	Type     string `json:"type"`
	Markdown string `json:"markdown"`
}

type recordBody struct {
	Text     *string `json:"text,omitempty"`
	Markdown *string `json:"markdown,omitempty"`
}

func (b recordBody) content(format string) *string {
	if format == "markdown" {
		return b.Markdown
	}
	return b.Text
}

func setReadFormat(query url.Values, format string, singleRecord bool) error {
	switch format {
	case "text":
		return nil
	case "markdown":
		query.Set("content_format", format)
		return nil
	case "blocks":
		if singleRecord {
			query.Set("content_format", format)
			return nil
		}
	}
	if singleRecord {
		return usage("--format must be text, markdown or blocks.")
	}
	return usage("--format must be text or markdown.")
}

func (o *options) listCommand(use, description, route string) *cobra.Command {
	format := "text"
	var notebook, parent, after, on, from, to string
	var withText bool
	var limit int
	search := strings.HasPrefix(use, "search ")
	diary := route == "/cli/diaries"
	command := &cobra.Command{Use: use, Short: description, Args: cobra.NoArgs}
	if search {
		command.Args = cobra.ExactArgs(1)
	}
	command.RunE = func(cmd *cobra.Command, args []string) error {
		if limit < 1 || limit > 100 {
			return usage("--limit must be between 1 and 100.")
		}
		if route == "/cli/folders" && notebook == "" {
			return usage("Specify --notebook with a notebook ID.")
		}
		if route == "/cli/notes" && !search && parent == "" {
			return usage("Specify --parent with a notebook or folder ID.")
		}
		query := url.Values{"limit": {strconv.Itoa(limit)}}
		if err := setReadFormat(query, format, false); err != nil {
			return err
		}
		if withText {
			query.Set("with_text", "true")
		}
		if diary {
			for _, filter := range []struct{ flag, value string }{{"date", on}, {"from", from}, {"to", to}} {
				if cmd.Flags().Changed(filter.flag) {
					parsed, err := time.Parse(time.DateOnly, filter.value)
					if err != nil || parsed.Year() == 0 || parsed.Format(time.DateOnly) != filter.value {
						return usage("--" + filter.flag + " must use YYYY-MM-DD.")
					}
					query.Set(filter.flag, filter.value)
				}
			}
			if on != "" && (from != "" || to != "") {
				return usage("Use --date alone or use --from and --to.")
			}
			if from != "" && to != "" && from > to {
				return usage("--from must be on or before --to.")
			}
		}
		for _, filter := range []struct{ parameter, flag, value string }{
			{"notebook_id", "--notebook", notebook},
			{"parent_id", "--parent", parent},
			{"after", "--after", after},
		} {
			if filter.value != "" {
				if !uuid.MatchString(filter.value) {
					return usage(filter.flag + " must be a UUID.")
				}
				query.Set(filter.parameter, filter.value)
			}
		}
		if search {
			text := strings.TrimSpace(args[0])
			if text == "" || utf8.RuneCountInString(text) > 200 {
				return usage("Search text must contain 1–200 characters.")
			}
			query.Set("q", text)
		}
		p, err := o.selected()
		if err != nil {
			return err
		}
		var result collection
		if _, err := p.get(cmd.Context(), route+"?"+query.Encode(), &result); err != nil {
			return err
		}
		if withText || format == "markdown" {
			for _, row := range result.Items {
				if row.content(format) == nil {
					return issue("unsupported_server", "This NingBook server did not return the requested body format.")
				}
			}
		}
		return o.showCollection(result, route)
	}
	flags := command.Flags()
	if route == "/cli/folders" || (search && !diary) {
		flags.StringVar(&notebook, "notebook", "", "Notebook ID")
	}
	if route == "/cli/folders" || route == "/cli/notes" {
		flags.StringVar(&parent, "parent", "", "Immediate parent notebook or folder ID")
	}
	if diary {
		flags.StringVar(&on, "date", "", "Diary date (YYYY-MM-DD)")
		flags.StringVar(&from, "from", "", "First diary date, inclusive (YYYY-MM-DD)")
		flags.StringVar(&to, "to", "", "Last diary date, inclusive (YYYY-MM-DD)")
	}
	if diary || route == "/cli/notes" {
		flags.BoolVar(&withText, "with-text", false, "Include the full body in the results")
		flags.StringVar(&format, "format", "text", "Body format (text or markdown). Markdown includes the full body")
	}
	flags.IntVar(&limit, "limit", 50, "Maximum rows on this page (1–100)")
	flags.StringVar(&after, "after", "", "Continue after the last result ID on the preceding page")
	return command
}

func (o *options) showCollection(result collection, route string) error {
	if o.json {
		if result.Items == nil {
			result.Items = []listedEntry{}
		}
		return o.printJSON(result)
	}
	if len(result.Items) == 0 {
		fmt.Fprintln(o.errOut, "No results.")
		return nil
	}
	if result.NextAfter != nil {
		fmt.Fprintln(o.errOut, "Next page: --after", terminalText(*result.NextAfter, false))
	}
	if result.Items[0].Markdown != nil || result.Items[0].Text != nil {
		for i, row := range result.Items {
			if i > 0 {
				fmt.Fprintln(o.out)
			}
			if route == "/cli/diaries" {
				_, err := fmt.Fprintf(o.out, "%s %s %s  ", terminalText(row.EntryDate, false),
					terminalText(row.EntryTime, false), terminalText(row.Timezone, false))
				if err != nil {
					return outputError(err)
				}
			}
			_, err := fmt.Fprintf(o.out, "%s  %s\n", terminalText(row.ID, false), terminalText(row.Title, false))
			if err != nil {
				return outputError(err)
			}
			content := row.Text
			if row.Markdown != nil {
				content = row.Markdown
			}
			if content != nil {
				if err := o.printText(*content); err != nil {
					return err
				}
			}
		}
		return nil
	}
	table := tabwriter.NewWriter(o.out, 0, 4, 2, ' ', 0)
	showSnippet := result.Items[0].Snippet != ""
	switch route {
	case "/cli/diaries":
		fmt.Fprint(table, "ID\tDATE\tTIME\tTIME ZONE\tTITLE")
	case "/cli/folders", "/cli/notes":
		fmt.Fprint(table, "ID\tPARENT\tTITLE")
	default:
		fmt.Fprint(table, "ID\tTITLE")
	}
	if showSnippet {
		fmt.Fprint(table, "\tMATCH")
	}
	fmt.Fprintln(table)
	for _, row := range result.Items {
		title := terminalText(row.Title, false)
		switch route {
		case "/cli/diaries":
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s", terminalText(row.ID, false),
				terminalText(row.EntryDate, false), terminalText(row.EntryTime, false), terminalText(row.Timezone, false), title)
		case "/cli/folders", "/cli/notes":
			fmt.Fprintf(table, "%s\t%s\t%s", terminalText(row.ID, false), terminalText(row.ParentID, false), title)
		default:
			fmt.Fprintf(table, "%s\t%s", terminalText(row.ID, false), title)
		}
		if showSnippet {
			fmt.Fprint(table, "\t", strings.Join(strings.Fields(terminalText(row.Snippet, false)), " "))
		}
		fmt.Fprintln(table)
	}
	return outputError(table.Flush())
}

func (o *options) recordCommand(kind, route string) *cobra.Command {
	var mediaDir, format string
	command := &cobra.Command{
		Use: "get <id>", Short: "Read the current body of a " + kind, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !uuid.MatchString(args[0]) {
				return usage("The " + kind + " ID must be a UUID.")
			}
			if cmd.Flags().Changed("media-dir") && strings.TrimSpace(mediaDir) == "" {
				return usage("--media-dir requires an output directory.")
			}
			query := url.Values{}
			if err := setReadFormat(query, format, true); err != nil {
				return err
			}
			p, err := o.selected()
			if err != nil {
				return err
			}
			var result noteContent
			path := route + "/" + args[0]
			readPath := path
			if len(query) != 0 {
				readPath += "?" + query.Encode()
			}
			if _, err := p.get(cmd.Context(), readPath, &result); err != nil {
				return err
			}
			content := result.content(format)
			hasBody := content != nil
			if format == "blocks" {
				hasBody = result.Blocks != nil && result.Version > 0
			}
			if !hasBody {
				return issue("unsupported_server", "This NingBook server did not return the requested body format.")
			}
			if mediaDir != "" {
				files, err := o.fetchAttachments(cmd.Context(), p, path, mediaDir, result.Version)
				if err != nil {
					return err
				}
				result.Media = &files
			}
			if o.json {
				return o.printJSON(result)
			}
			if format == "blocks" {
				return o.printBlocks(result.Version, *result.Blocks)
			}
			return o.printText(*content)
		},
	}
	command.Flags().StringVar(&mediaDir, "media-dir", "", "Download attached media into this directory")
	command.Flags().StringVar(&format, "format", "text", "Body format (text, markdown or blocks)")
	return command
}

func (o *options) printBlocks(version int, blocks []recordBlock) error {
	if _, err := fmt.Fprintln(o.out, "Version", version); err != nil {
		return outputError(err)
	}
	for _, block := range blocks {
		if _, err := fmt.Fprintf(o.out, "\n[%d] %s\n", block.Index, terminalText(block.Type, false)); err != nil {
			return outputError(err)
		}
		if err := o.printText(block.Markdown); err != nil {
			return err
		}
	}
	return nil
}

func (o *options) printText(value string) error {
	text := terminalText(value, true)
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	_, err := io.WriteString(o.out, text)
	return outputError(err)
}

func (o *options) doctorCommand() *cobra.Command {
	return &cobra.Command{
		Use: "doctor", Short: "Check the server and credential store", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := o.selected()
			if err != nil {
				return err
			}
			var result struct {
				Version    string `json:"backend_version"`
				Enabled    bool   `json:"cli_read_enabled"`
				SSHEnabled bool   `json:"cli_ssh_enabled"`
			}
			err = newAPI(p.config.Server).call(cmd.Context(), http.MethodGet, "/capabilities", "", nil, &result)
			if err != nil {
				return err
			}
			if !result.Enabled {
				return issue("unsupported_server", "This NingBook server does not advertise CLI read access.")
			}
			if p.config.SSHGrant != "" && !result.SSHEnabled {
				return issue("unsupported_server", "This NingBook server does not advertise SSH authorization.")
			}
			if p.config.Store == "keyring" {
				if _, err := keyring.Get(keyringService, p.keyringEntry()); err != nil && !errors.Is(err, keyring.ErrNotFound) {
					return p.storeError()
				}
			} else if err := checkPrivate(p.dir, true); err != nil && !errors.Is(err, os.ErrNotExist) {
				return p.storeError()
			}
			if o.json {
				return o.printJSON(map[string]any{
					"profile": p.name, "server": p.config.Server, "backend_version": result.Version,
					"cli_read_enabled": result.Enabled, "cli_ssh_enabled": result.SSHEnabled,
					"credential_store": p.config.Store,
				})
			}
			_, err = fmt.Fprintf(o.out, "NingBook %s at %s · CLI read access enabled\nCredential store: %s\n",
				terminalText(result.Version, false), p.config.Server, p.config.Store)
			return outputError(err)
		},
	}
}

func (o *options) printJSON(value any) error {
	return outputError(json.NewEncoder(o.out).Encode(value))
}

func outputError(err error) error {
	if err != nil {
		return issue("output_error", "Could not write the command output.")
	}
	return nil
}

func terminalText(text string, multiline bool) string {
	return strings.Map(func(r rune) rune {
		if multiline && (r == '\n' || r == '\t') {
			return r
		}
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
}
