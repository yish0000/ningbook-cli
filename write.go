package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

const maxWriteTextBytes = 8 << 20

type writeInput struct {
	RequestID string `json:"request_id"`
	Format    string `json:"format"`
	Text      string `json:"text"`
}

type writeOptions struct {
	input writeInput
	file  string
}

type writeReceipt struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Operation string `json:"operation"`
	RequestID string `json:"request_id"`
	Version   int64  `json:"version"`
	ChangeSeq int64  `json:"change_seq"`
}

type writeFailure struct {
	requestID string
	err       error
}

func (e *writeFailure) Error() string { return e.err.Error() }
func (e *writeFailure) Unwrap() error { return e.err }

func (w *writeOptions) flags(command *cobra.Command) {
	flags := command.Flags()
	flags.StringVar(&w.file, "file", "-", "UTF-8 body file, or - for standard input")
	flags.StringVar(&w.input.Format, "format", "text", "Input format (text or markdown)")
	flags.StringVar(&w.input.RequestID, "request-id", "", "UUID to reuse on retries of this write")
}

func (w *writeOptions) read(command *cobra.Command) error {
	if w.input.Format != "text" && w.input.Format != "markdown" {
		return usage("--format must be text or markdown.")
	}
	if command.Flags().Changed("request-id") && !uuid.MatchString(w.input.RequestID) {
		return usage("--request-id must be a UUID.")
	}
	source := command.InOrStdin()
	if w.file == "-" {
		if file, ok := source.(*os.File); ok && !command.Flags().Changed("file") {
			if info, err := file.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
				return usage("Pipe the body to standard input or specify --file.")
			}
		}
	} else {
		file, err := os.Open(w.file)
		if err != nil {
			return usage(fmt.Sprintf("Could not open the body file: %v", err))
		}
		defer file.Close()
		source = file
	}
	raw, err := io.ReadAll(io.LimitReader(source, maxWriteTextBytes+1))
	if err != nil {
		return usage(fmt.Sprintf("Could not read the body: %v", err))
	}
	if len(raw) > maxWriteTextBytes || !utf8.Valid(raw) {
		return usage("The body must be UTF-8 and at most 8 MiB.")
	}
	w.input.Text = strings.TrimPrefix(string(raw), "\ufeff")
	if strings.TrimSpace(w.input.Text) == "" {
		return usage("Provide a nonempty body.")
	}
	if w.input.RequestID == "" {
		w.input.RequestID, err = newRequestID()
		if err != nil {
			return err
		}
	}
	return nil
}

func newRequestID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", issue("request_id_error", "Could not generate a write request ID.")
	}
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]), nil
}

func (o *options) write(ctx context.Context, path, requestID, operation string, payload any) error {
	p, err := o.selected()
	if err != nil {
		return err
	}
	var receipt writeReceipt
	_, err = p.authorized(ctx, func(a *api, token string) error {
		return a.call(ctx, http.MethodPost, path, token, payload, &receipt)
	})
	if err != nil {
		return &writeFailure{requestID: requestID, err: err}
	}
	if !uuid.MatchString(receipt.ID) || !strings.EqualFold(receipt.RequestID, requestID) ||
		receipt.Operation != operation || receipt.Version < 1 || receipt.ChangeSeq < 1 {
		return &writeFailure{requestID: requestID, err: issue("invalid_response", "NingBook returned an invalid write receipt.")}
	}
	if o.json {
		return o.printJSON(receipt)
	}
	_, err = fmt.Fprintf(o.out, "%s  version %d  request %s\n", receipt.ID, receipt.Version, receipt.RequestID)
	return outputError(err)
}

func (o *options) createCommand(kind, route string) *cobra.Command {
	var w writeOptions
	var parent, title, date, clock, zone string
	command := &cobra.Command{
		Use: "create", Short: "Create a " + kind, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			title = strings.TrimSpace(title)
			if utf8.RuneCountInString(title) > 200 {
				return usage("--title must contain at most 200 characters.")
			}
			if kind == "note" {
				if !uuid.MatchString(parent) || title == "" {
					return usage("Specify a parent UUID with --parent and a title with --title.")
				}
			} else {
				if day, err := time.Parse(time.DateOnly, date); err != nil || day.Year() < 1 || day.Format(time.DateOnly) != date {
					return usage("--date must use YYYY-MM-DD.")
				}
				format := "15:04"
				if len(clock) == len(time.TimeOnly) {
					format = time.TimeOnly
				}
				if value, err := time.Parse(format, clock); err != nil || value.Format(format) != clock {
					return usage("--time must use HH:MM or HH:MM:SS.")
				}
				if strings.TrimSpace(zone) == "" {
					return usage("Specify an IANA time zone with --timezone, such as Asia/Shanghai.")
				}
			}
			if err := w.read(cmd); err != nil {
				return err
			}
			payload := struct {
				writeInput
				Title    string `json:"title"`
				Parent   string `json:"parent_id,omitempty"`
				Date     string `json:"entry_date,omitempty"`
				Time     string `json:"entry_time,omitempty"`
				Timezone string `json:"timezone,omitempty"`
			}{w.input, title, parent, date, clock, zone}
			return o.write(cmd.Context(), route, w.input.RequestID, "create", payload)
		},
	}
	w.flags(command)
	flags := command.Flags()
	flags.StringVar(&title, "title", "", "Record title")
	if kind == "note" {
		flags.StringVar(&parent, "parent", "", "Parent notebook or folder UUID")
	} else {
		flags.StringVar(&date, "date", "", "Diary date (YYYY-MM-DD)")
		flags.StringVar(&clock, "time", "", "Diary time (HH:MM or HH:MM:SS)")
		flags.StringVar(&zone, "timezone", "", "IANA time zone (for example Asia/Shanghai)")
	}
	return command
}

func (o *options) modifyCommand(kind, route string) *cobra.Command {
	var w writeOptions
	var mode string
	var version, block int64
	command := &cobra.Command{
		Use: "modify <id>", Short: "Append to or replace the body of a " + kind, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !uuid.MatchString(args[0]) {
				return usage("The " + kind + " ID must be a UUID.")
			}
			if mode != "append" && mode != "replace" {
				return usage("--mode must be append or replace.")
			}
			if cmd.Flags().Changed("block") && (mode != "replace" || block < 1) {
				return usage("--block requires replace mode and a positive block number.")
			}
			if (mode == "replace" || cmd.Flags().Changed("if-version")) && version < 1 {
				return usage("--if-version must be a positive record version when supplied and is required for replace.")
			}
			if err := w.read(cmd); err != nil {
				return err
			}
			payload := struct {
				writeInput
				Mode    string `json:"mode"`
				Version int64  `json:"if_version,omitempty"`
				Block   int64  `json:"block_index,omitempty"`
			}{w.input, mode, version, block}
			return o.write(cmd.Context(), route+"/"+args[0]+"/modify", w.input.RequestID, mode, payload)
		},
	}
	w.flags(command)
	command.Flags().StringVar(&mode, "mode", "", "Write mode (append or replace)")
	command.Flags().Int64Var(&version, "if-version", 0, "Expected version (required for replace)")
	command.Flags().Int64Var(&block, "block", 0, "Replace one numbered top-level block")
	return command
}
