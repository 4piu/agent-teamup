package cli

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
	"time"

	"github.com/google/uuid"
)

type workerCommand struct {
	verb, member, host, template, folder, model, effort, name, description, adapter, conversation, before, autocompact string
	limit                                                                                                              int
	json, yes                                                                                                          bool
}

func parseWorkerCommand(args []string) (workerCommand, error) {
	usage := errors.New("usage: teamup agent list | hosts | create | add | start | stop | pause | resume | clear | compact | stop-task | model | remove | history")
	if len(args) == 0 {
		return workerCommand{}, usage
	}
	c := workerCommand{verb: args[0], limit: 20, conversation: "keep", autocompact: "auto"}
	flags := map[string]*string{}
	needsMember := false
	switch c.verb {
	case "list", "hosts":
	case "create":
		flags = map[string]*string{"--host": &c.host, "--template": &c.template, "--folder": &c.folder, "--model": &c.model, "--effort": &c.effort, "--name": &c.name, "--description": &c.description, "--autocompact": &c.autocompact}
	case "add":
		c.conversation = ""
		flags = map[string]*string{"--host": &c.host, "--template": &c.template, "--adapter": &c.adapter, "--conversation": &c.conversation, "--name": &c.name, "--description": &c.description, "--autocompact": &c.autocompact}
	case "start", "stop", "pause", "resume", "clear", "compact", "stop-task":
		needsMember = true
	case "model":
		needsMember = true
		flags = map[string]*string{"--model": &c.model, "--effort": &c.effort}
	case "remove":
		needsMember = true
		flags = map[string]*string{"--conversation": &c.conversation}
	case "history":
		needsMember = true
		flags = map[string]*string{"--before": &c.before}
	default:
		return c, usage
	}
	seen := map[string]bool{}
	for i := 1; i < len(args); i++ {
		flag := args[i]
		if !strings.HasPrefix(flag, "-") {
			if !needsMember || c.member != "" {
				return c, usage
			}
			c.member = flag
			continue
		}
		if seen[flag] {
			return c, fmt.Errorf("%s was specified more than once", flag)
		}
		seen[flag] = true
		switch {
		case flag == "--json":
			c.json = true
		case flag == "--yes" && c.verb == "remove":
			c.yes = true
		case flag == "--limit" && c.verb == "history":
			if i+1 == len(args) {
				return c, errors.New("--limit requires one value")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 || n > 100 {
				return c, errors.New("--limit must be 1-100")
			}
			c.limit = n
		case flags[flag] != nil:
			if i+1 == len(args) || strings.HasPrefix(args[i+1], "--") {
				return c, fmt.Errorf("%s requires one value", flag)
			}
			i++
			*flags[flag] = args[i]
		default:
			return c, usage
		}
	}
	if (c.verb == "create" || c.verb == "add") && c.autocompact != "auto" {
		valid := c.autocompact != ""
		for _, digit := range c.autocompact {
			valid = valid && digit >= '0' && digit <= '9'
		}
		c.autocompact = strings.TrimLeft(c.autocompact, "0")
		if !valid || c.autocompact == "" {
			return c, errors.New("--autocompact must be auto or a number of tokens")
		}
	}
	if needsMember && c.member == "" {
		return c, errors.New("an agent ID or exact name is required")
	}
	required := []string{}
	if c.verb == "create" {
		required = []string{"--template", "--folder", "--model", "--name"}
	}
	if c.verb == "add" {
		required = []string{"--template", "--adapter", "--conversation", "--name"}
	}
	if c.verb == "model" {
		required = []string{"--model"}
	}
	for _, flag := range required {
		if *flags[flag] == "" {
			return c, fmt.Errorf("%s is required", flag)
		}
	}
	if c.verb == "remove" && c.conversation != "keep" && c.conversation != "archive" && c.conversation != "delete" {
		return c, errors.New("--conversation must be keep, archive or delete")
	}
	if c.verb == "remove" && !c.yes {
		return c, fmt.Errorf("Add --yes to remove %s.", c.member)
	}
	return c, nil
}

// AgentMenuPassiveRead marks agent JSON reads made by the terminal menu.
// Interactive shell commands keep their usual use intent.
const AgentMenuPassiveRead = "TEAMUP_AGENT_MENU_PASSIVE_READ"

func runWorker(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	c, err := parseWorkerCommand(args)
	if err != nil {
		return workerDiagnostic(stderr, err, ExitUsage)
	}
	ctx := context.Background()
	acquire := ensureChatClient
	if c.json && os.Getenv(AgentMenuPassiveRead) == "1" {
		switch c.verb {
		case "list", "hosts", "history":
			acquire = probeChatClient
		}
	}
	client, err := acquire(ctx)
	if err != nil {
		return workerDiagnostic(stderr, err, ExitFailure)
	}
	defer client.close()
	session, err := client.bootstrap(ctx, false)
	if err != nil {
		return workerDiagnostic(stderr, err, ExitFailure)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), chatRequestTimeout)
		defer cancel()
		_ = client.closeSession(closeCtx, session)
	}()
	code, err := runWorkerWithClient(ctx, client, session.Handle, c, stdout)
	if err != nil {
		return workerDiagnostic(stderr, err, code)
	}
	return code
}

func workerDiagnostic(w io.Writer, err error, code int) int {
	var api *cliAPIError
	if errors.As(err, &api) {
		_, _ = fmt.Fprintln(w, api.Message)
	} else {
		_, _ = fmt.Fprintln(w, err)
	}
	return code
}

type workerMember struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	DisplayName string `json:"display_name"`
	Membership  string `json:"membership"`
	ControlMode string `json:"control_mode"`
	MailPaused  bool   `json:"mail_paused"`
	Presence    string `json:"presence"`
	Activity    *struct {
		Status string `json:"status"`
	} `json:"activity"`
	Worker *struct {
		Limits   []any   `json:"limits"`
		State    string  `json:"state"`
		SubState *string `json:"sub_state"`
		HostID   string  `json:"host_id"`
		Model    *string `json:"model"`
	} `json:"worker"`
}

type workerHost struct {
	HostID      string `json:"host_id"`
	DisplayName string `json:"display_name"`
	Report      *struct {
		Adapters []struct {
			Adapter string `json:"adapter"`
			Models  []struct {
				Model   string   `json:"model"`
				Efforts []string `json:"efforts"`
			} `json:"models"`
		} `json:"adapters"`
	} `json:"report"`
}

type workerReceipt struct {
	CommandID  string  `json:"command_id"`
	Kind       string  `json:"kind"`
	State      string  `json:"state"`
	ResultText *string `json:"result_text"`
	CreatedAt  string  `json:"created_at"`
}

func runWorkerWithClient(ctx context.Context, client *chatAPIClient, handle string, c workerCommand, out io.Writer) (int, error) {
	request := func(method, path string, body any) ([]byte, error) {
		var raw []byte
		var err error
		if body != nil {
			raw, err = json.Marshal(body)
			if err != nil {
				return nil, err
			}
		}
		data, _, err := client.request(ctx, method, path, raw, handle, nil)
		return data, err
	}
	var members []workerMember
	var hosts []workerHost
	readMembers := func() ([]byte, error) {
		raw, err := request(http.MethodGet, "/v1/members", nil)
		if err == nil {
			var page struct {
				Members []workerMember `json:"members"`
			}
			err = json.Unmarshal(raw, &page)
			members = page.Members
		}
		return raw, err
	}
	readHosts := func() ([]byte, error) {
		raw, err := request(http.MethodGet, "/v1/hosts", nil)
		if err == nil {
			var page struct {
				Hosts []workerHost `json:"hosts"`
			}
			err = json.Unmarshal(raw, &page)
			hosts = page.Hosts
		}
		return raw, err
	}
	emitJSON := func(raw []byte) (int, error) {
		_, err := out.Write(raw)
		if err == nil && (len(raw) == 0 || raw[len(raw)-1] != '\n') {
			_, err = io.WriteString(out, "\n")
		}
		return ExitOK, err
	}
	if c.verb == "hosts" {
		raw, err := readHosts()
		if err != nil {
			return ExitFailure, err
		}
		if c.json {
			return emitJSON(raw)
		}
		for _, h := range hosts {
			if _, err = fmt.Fprintf(out, "%s (%s)\n", h.DisplayName, h.HostID); err != nil {
				return ExitFailure, err
			}
			if h.Report == nil {
				continue
			}
			for _, a := range h.Report.Adapters {
				models := make([]string, 0, len(a.Models))
				for _, m := range a.Models {
					models = append(models, m.Model)
				}
				if _, err = fmt.Fprintf(out, "  %s: %s\n", a.Adapter, strings.Join(models, ", ")); err != nil {
					return ExitFailure, err
				}
			}
		}
		return ExitOK, nil
	}
	if c.verb == "list" {
		raw, err := readMembers()
		if err != nil {
			return ExitFailure, err
		}
		if c.json {
			return emitJSON(raw)
		}
		if _, err = readHosts(); err != nil {
			return ExitFailure, err
		}
		for _, m := range members {
			if m.Kind != "agent" {
				continue
			}
			host, model := "—", "—"
			limits := ""
			badge := ""
			if m.Worker != nil {
				if len(m.Worker.Limits) > 0 {
					limits = RuntimeLimitsCell(m.Worker.Limits, time.Now())
				}
				badge = map[string]string{"starting": "Starting", "running": "Idle", "recovering": "Recovering", "limited": "limited", "stopped": "Stopped", "needs_you": "Needs you"}[m.Worker.State]
				if m.Worker.State == "running" && m.Worker.SubState != nil && *m.Worker.SubState == "busy" {
					badge = "Working"
				}
				online := false
				for _, h := range hosts {
					if h.HostID == m.Worker.HostID {
						host = h.DisplayName
						online = true
					}
				}
				if !online {
					badge = "Agent manager offline"
				}
				if m.Worker.Model != nil {
					model = *m.Worker.Model
				}
			} else if m.ControlMode == "managed" {
				badge = "Not reported yet"
				data, e := request(http.MethodGet, "/v1/workers/"+url.PathEscape(m.ID)+"/commands?limit=1", nil)
				if e != nil {
					return ExitFailure, e
				}
				var page struct {
					Items []workerReceipt `json:"items"`
				}
				if e = json.Unmarshal(data, &page); e != nil {
					return ExitFailure, e
				}
				if len(page.Items) > 0 && (page.Items[0].Kind == "create" || page.Items[0].Kind == "add_existing") && page.Items[0].State == "pending" {
					badge = "Creating…"
				}
			} else {
				badge = "Offline"
				if m.Presence == "online" {
					badge = "Online"
					if m.Activity != nil && m.Activity.Status == "busy" {
						badge = "Working"
					} else if m.Activity != nil && m.Activity.Status == "idle" {
						badge = "Idle"
					}
				}
			}
			if m.MailPaused {
				badge += " · messages paused"
			}
			line := fmt.Sprintf("%s  %s  %s  %s", m.DisplayName, badge, host, model)
			if limits != "" {
				line += "  " + limits
			}
			if _, err = fmt.Fprintln(out, line); err != nil {
				return ExitFailure, err
			}
		}
		return ExitOK, nil
	}
	if c.verb == "create" || c.verb == "add" {
		if c.host == "" {
			if _, err := readHosts(); err != nil {
				return ExitFailure, err
			}
			switch len(hosts) {
			case 0:
				return ExitFailure, errors.New("Managed agents are starting or not running. Check them in Settings.")
			case 1:
				c.host = hosts[0].HostID
			default:
				return ExitFailure, errors.New("More than one machine can run agents. Teamup can't choose between them yet.")
			}
		}
		if c.verb == "create" && c.effort == "" {
			if hosts == nil {
				if _, err := readHosts(); err != nil {
					return ExitFailure, err
				}
			}
			for _, host := range hosts {
				if host.HostID == c.host && host.Report != nil {
					for _, adapter := range host.Report.Adapters {
						for _, model := range adapter.Models {
							if model.Model == c.model && len(model.Efforts) > 0 {
								return ExitUsage, errors.New("--effort is required for this model")
							}
						}
					}
				}
			}
		}

		args := map[string]any{"host": c.host, "template": c.template, "display_name": c.name, "description": c.description}
		args["autocompact"] = "auto"
		if c.autocompact != "" && c.autocompact != "auto" {
			// Preserve integer precision; the host owns the supported range.
			args["autocompact"] = json.Number(c.autocompact)
		}
		kind := "create"
		if c.verb == "create" {
			args["folder"] = c.folder
			args["model"] = c.model
			args["effort"] = nil
			if c.effort != "" {
				args["effort"] = c.effort
			}
		} else {
			kind = "add_existing"
			args["adapter"] = c.adapter
			args["conversation"] = c.conversation
		}
		raw, err := request(http.MethodPost, "/v1/workers", map[string]any{"kind": kind, "args": args, "idempotency_key": uuid.NewString()})
		if err != nil {
			return ExitFailure, err
		}
		var response struct {
			Command workerReceipt `json:"command"`
		}
		if err = json.Unmarshal(raw, &response); err != nil {
			return ExitFailure, err
		}
		code := workerExit(response.Command)
		if c.json {
			_, err = emitJSON(raw)
			return code, err
		}
		if code != ExitOK && response.Command.ResultText != nil && *response.Command.ResultText != "" {
			return code, errors.New(*response.Command.ResultText)
		}
		text := "Creating"
		if c.verb == "add" {
			text = "Adding"
		}
		_, err = fmt.Fprintf(out, "%s %s… (%s)\n", text, c.name, response.Command.CommandID)
		return code, err
	}
	memberID, name := c.member, c.member
	if !strings.HasPrefix(memberID, "mem_") {
		if _, err := readMembers(); err != nil {
			return ExitFailure, err
		}
		count := 0
		for _, m := range members {
			if m.Kind == "agent" && m.DisplayName == c.member {
				count++
				memberID = m.ID
				name = m.DisplayName
			}
		}
		if count != 1 {
			return ExitUsage, fmt.Errorf("No single agent is called %s.", c.member)
		}
	}
	path := "/v1/workers/" + url.PathEscape(memberID) + "/commands"
	if c.verb == "history" {
		query := url.Values{"limit": {strconv.Itoa(c.limit)}}
		if c.before != "" {
			query.Set("before", c.before)
		}
		raw, err := request(http.MethodGet, path+"?"+query.Encode(), nil)
		if err != nil {
			return ExitFailure, err
		}
		if c.json {
			return emitJSON(raw)
		}
		var page struct {
			Items []workerReceipt `json:"items"`
		}
		if err = json.Unmarshal(raw, &page); err != nil {
			return ExitFailure, err
		}
		for _, item := range page.Items {
			text := ""
			if item.ResultText != nil {
				text = *item.ResultText
			}
			if _, err = fmt.Fprintf(out, "%s  %s  %s  %s\n", item.CreatedAt, item.Kind, item.State, text); err != nil {
				return ExitFailure, err
			}
		}
		return ExitOK, nil
	}
	kind := strings.ReplaceAll(c.verb, "-", "_")
	args := map[string]any{}
	if c.verb == "model" {
		kind = "change_model"
		args["model"] = c.model
		args["effort"] = nil
		if c.effort != "" {
			args["effort"] = c.effort
		}
	}
	if c.verb == "remove" {
		args["conversation"] = c.conversation
	}
	raw, err := request(http.MethodPost, path, map[string]any{"kind": kind, "args": args, "idempotency_key": uuid.NewString()})
	if err != nil {
		return ExitFailure, err
	}
	// Commands are returned directly by the member command route.
	var receipt workerReceipt
	if err = json.Unmarshal(raw, &receipt); err != nil {
		return ExitFailure, err
	}
	code := workerExit(receipt)
	if c.json {
		_, err = emitJSON(raw)
		return code, err
	}
	if c.verb == "remove" {
		_, err = fmt.Fprintf(out, "Removing %s… (%s)\n", name, receipt.CommandID)
	} else {
		text := kind + ": " + receipt.State
		if receipt.ResultText != nil && *receipt.ResultText != "" {
			text += " · " + *receipt.ResultText
		}
		_, err = fmt.Fprintln(out, text)
	}
	return code, err
}

func workerExit(receipt workerReceipt) int {
	if receipt.State == "refused" || receipt.State == "failed" {
		return ExitFailure
	}
	return ExitOK
}
