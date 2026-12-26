package main

import (
	"fmt"
	"net/http"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

type taskReminder struct {
	Time     string `json:"time"`
	Minutes  int    `json:"minutes"`
	Timezone string `json:"timezone"`
}

type task struct {
	Reminder *taskReminder `json:"reminder,omitempty"`
	ID       string        `json:"id"`
	Version  int64         `json:"version"`
	Text     string        `json:"text,omitempty"`
	Start    *string       `json:"start,omitempty"`
	Due      *string       `json:"due"`
	Group    string        `json:"group,omitempty"`
}

func (t task) label() string {
	if t.Due == nil {
		return "unscheduled"
	}
	date := *t.Due
	if t.Start != nil {
		date = *t.Start + ".." + date
	}
	if r := t.Reminder; r != nil {
		date += fmt.Sprintf(" %s (%s, %d min early)", r.Time, r.Timezone, r.Minutes)
	}
	return date
}

func (o *options) taskCommand() *cobra.Command {
	root := &cobra.Command{Use: "task", Short: "Manage authorized independent tasks only"}
	var today bool
	list := &cobra.Command{Use: "list", Short: "List open independent tasks", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		p, err := o.selected()
		if err != nil {
			return err
		}
		date := time.Now().Format(time.DateOnly)
		path := "/cli/tasks"
		if today {
			path += "?today=" + date
		}
		var items = []task{}
		after := ""
		for {
			var page struct {
				Items []task `json:"items"`
				Next  string `json:"next_after"`
			}
			url := path
			if after != "" {
				separator := "?"
				if today {
					separator = "&"
				}
				url = path + separator + "after=" + after
			}
			if _, err := p.get(cmd.Context(), url, &page); err != nil {
				return err
			}
			for _, item := range page.Items {
				if today {
					item.Group = "today"
					if item.Due != nil && *item.Due < date {
						item.Group = "overdue"
					}
				}
				items = append(items, item)
			}
			if page.Next == "" {
				break
			}
			if !uuid.MatchString(page.Next) || page.Next <= after {
				return issue("invalid_response", "Invalid task cursor.")
			}
			after = page.Next
		}
		if o.json {
			return o.printJSON(map[string]any{"scope": "independent_tasks", "items": items})
		}
		for _, item := range items {
			if _, err = fmt.Fprintf(o.out, "%s  v%d  %s  %s  %s\n", terminalText(item.ID, false), item.Version, item.Group, terminalText(item.label(), false), terminalText(item.Text, false)); err != nil {
				return outputError(err)
			}
		}
		return nil
	}}
	list.Flags().BoolVar(&today, "today", false, "Include overdue and active tasks only")
	root.AddCommand(list)
	for _, action := range []string{"add", "complete", "reminder"} {
		var date, request, at, zone string
		var advance int
		var noDate, cancel bool
		var revision int64
		use := "add <text>"
		if action == "complete" {
			use = "complete <id>"
		} else if action == "reminder" {
			use = "reminder <id>"
		}
		command := &cobra.Command{Use: use, Short: action + " an independent task", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			arg := strings.TrimSpace(args[0])
			path := "/cli/tasks"
			payload := map[string]any{}
			var reminder *taskReminder
			if action == "add" {
				if arg == "" || !utf8.ValidString(arg) || utf8.RuneCountInString(arg) > 2000 {
					return usage("Enter 1–2000 characters.")
				}
				payload["text"] = arg
				if cmd.Flags().Changed("date") {
					parsed, err := time.Parse(time.DateOnly, date)
					if err != nil || parsed.Year() < 1 || noDate {
						return usage("Use --date YYYY-MM-DD or --no-date.")
					}
					payload["due"] = date
				} else if !noDate {
					payload["due"] = time.Now().Format(time.DateOnly)
					payload["default_today"] = true
				}
			} else {
				if !uuid.MatchString(arg) {
					return usage("Use a task UUID.")
				}
				path += "/" + arg + "/" + action
				if action == "reminder" {
					if revision < 1 || cancel == cmd.Flags().Changed("time") {
						return usage("Use --if-version N with either --time HH:MM or --cancel.")
					}
					payload["version"] = revision
					payload["reminder"] = nil
				}
			}
			if cmd.Flags().Changed("time") {
				parsed, err := time.Parse("15:04", at)
				if err != nil || parsed.Format("15:04") != at || noDate || advance < 0 || advance > 1440 {
					return usage("Use --time HH:MM with a date and --advance 0..1440 minutes.")
				}
				if zone != "device" {
					if zone == "" || zone == "Local" {
						return usage("Use an IANA --timezone or device.")
					}
					loc, err := time.LoadLocation(zone)
					if err != nil {
						return usage("Unknown IANA --timezone.")
					}
					if action == "add" && !cmd.Flags().Changed("date") {
						payload["due"] = time.Now().In(loc).Format(time.DateOnly)
					}
				}
				reminder = &taskReminder{Time: at, Minutes: advance, Timezone: zone}
				payload["reminder"] = reminder
			} else if cmd.Flags().Changed("advance") || cmd.Flags().Changed("timezone") {
				return usage("--advance and --timezone require --time HH:MM.")
			}
			if cmd.Flags().Changed("request-id") && !uuid.MatchString(request) {
				return usage("--request-id must be a UUID.")
			}
			p, err := o.selected()
			if err != nil {
				return err
			}
			if reminder != nil || action == "reminder" {
				var caps struct {
					Reminders bool `json:"cli_task_reminders"`
					Updates   bool `json:"task_reminder_updates"`
				}
				if err := newAPI(p.config.Server).call(cmd.Context(), http.MethodGet, "/capabilities", "", nil, &caps); err != nil {
					return err
				}
				if !caps.Reminders || action == "reminder" && !caps.Updates {
					return issue("unsupported_server", "Server does not support timed reminders. No changes made.")
				}
			}
			if request == "" {
				request, err = newRequestID()
				if err != nil {
					return err
				}
			}
			payload["request_id"] = request
			var receipt struct {
				task
				Request        string `json:"request_id"`
				ReminderStatus string `json:"reminder_status,omitempty"`
			}
			_, err = p.authorized(cmd.Context(), func(a *api, token string) error {
				return a.call(cmd.Context(), http.MethodPost, path, token, payload, &receipt)
			})
			if err == nil && (!uuid.MatchString(receipt.ID) || !strings.EqualFold(receipt.Request, request) || receipt.Version < 1) {
				err = issue("invalid_response", "Invalid task receipt.")
			}
			if err == nil && action == "reminder" {
				if !strings.EqualFold(receipt.ID, arg) || receipt.Version != revision+1 || cancel && receipt.Reminder != nil {
					err = issue("invalid_response", "Invalid reminder receipt.")
				}
				receipt.ReminderStatus = "pending_device_sync"
			}
			if err == nil && reminder != nil {
				if receipt.Reminder == nil || *receipt.Reminder != *reminder || action == "add" && receipt.Due == nil {
					err = issue("invalid_response", "Reminder was not confirmed by the server.")
				} else {
					receipt.ReminderStatus = "pending_device_sync"
				}
			}
			if err != nil {
				return &writeFailure{requestID: request, err: err}
			}
			if o.json {
				if action == "complete" {
					return o.printJSON(map[string]any{"id": receipt.ID, "version": receipt.Version, "request_id": receipt.Request, "completed": true})
				}
				return o.printJSON(receipt)
			}
			label := "completed"
			if action == "reminder" {
				label = "reminder updated, awaiting device sync"
				if cancel {
					label = "reminder cancelled, awaiting device sync"
				}
			}
			if action == "add" {
				label = terminalText(receipt.label(), false) + " " + terminalText(receipt.Text, false)
				if reminder != nil {
					label += " [reminder saved, awaiting device sync]"
				}
			}
			_, err = fmt.Fprintf(o.out, "%s  %s  version %d  request %s\n", receipt.ID, label, receipt.Version, request)
			return outputError(err)
		}}
		command.Flags().StringVar(&request, "request-id", "", "UUID to reuse when retrying")
		if action == "add" {
			command.Flags().StringVar(&date, "date", "", "Due date YYYY-MM-DD (default today)")
			command.Flags().BoolVar(&noDate, "no-date", false, "Leave unscheduled")
		}
		if action == "reminder" {
			command.Flags().Int64Var(&revision, "if-version", 0, "Current version from task list")
			command.Flags().BoolVar(&cancel, "cancel", false, "Cancel the calendar reminder")
		}
		if action != "complete" {
			command.Flags().StringVar(&at, "time", "", "Request a calendar reminder at HH:MM (24-hour)")
			command.Flags().IntVar(&advance, "advance", 0, "Minutes before --time to notify (0..1440)")
			command.Flags().StringVar(&zone, "timezone", "device", "Receiving device time or IANA zone for --time")
		}
		root.AddCommand(command)
	}
	return root
}
