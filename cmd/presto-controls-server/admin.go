package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"presto-controls-server/internal/alerts"
	"presto-controls-server/internal/api"
	"presto-controls-server/internal/ops"
	"presto-controls-server/internal/web"
	"presto-shared/wire"
)

func tlsKeyPair(certPath, keyPath string) (tls.Certificate, error) {
	return tls.LoadX509KeyPair(certPath, keyPath)
}

// adminRequest is one line on the admin socket.
type adminRequest struct {
	Args []string `json:"args"`
}

// adminResponse answers it.
type adminResponse struct {
	Output string `json:"output"`
	Error  string `json:"error,omitempty"`
}

func startAdmin(ctx context.Context, path string, srv *api.Server, eng *alerts.Engine, log *slog.Logger) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		ln.Close()
		return nil, err
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Minute))
				var req adminRequest
				if err := json.NewDecoder(io.LimitReader(c, 1<<16)).Decode(&req); err != nil {
					return
				}
				out, err := runAdmin(ctx, srv, eng, req.Args)
				resp := adminResponse{Output: out}
				if err != nil {
					resp.Error = err.Error()
				}
				log.Info("admin command", "args", strings.Join(req.Args, " "), "err", resp.Error)
				_ = json.NewEncoder(c).Encode(resp)
			}()
		}
	}()
	return ln, nil
}

func adminClient(path string, args []string) error {
	if len(args) == 0 {
		args = []string{"help"}
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := json.NewEncoder(c).Encode(adminRequest{Args: args}); err != nil {
		return err
	}
	var resp adminResponse
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&resp); err != nil {
		return err
	}
	fmt.Print(resp.Output)
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	return nil
}

// console is the name in the change log for this command line.
const console = "console"

const adminHelp = `commands:
  requests                     pending enrollment requests
  approve <request_id> <name>  approve one (check its ID against the device screen)
  reject <request_id>
  list                         the phones
  revoke <id>
  rename <id> <name>
  settings <device_id> <json>  replace the settings document and push it
  update-add <file>            put a system update on the Updates page (a file
                               the server's user can read; installs nothing)
  events [device_id]
  storage
  alerts [all]                 active alerts (or the last 50)
  test-alert                   send a test alert to every channel
  admins                       who can log in to the web page
  admin-add <name>             add one, or reset the password; prints a new password
  admin-remove <name>
  audit                        who changed what
`

func findID(ctx context.Context, srv *api.Server, prefix string) (string, error) {
	prefix = strings.ToLower(strings.ReplaceAll(prefix, "-", ""))
	ids, err := srv.Store.ListIdentities(ctx, "")
	if err != nil {
		return "", err
	}
	var found []string
	for _, i := range ids {
		if strings.HasPrefix(i.ID, prefix) {
			found = append(found, i.ID)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", fmt.Errorf("no phone matches %q", prefix)
	}
	return "", fmt.Errorf("%q is ambiguous", prefix)
}

func runAdmin(ctx context.Context, srv *api.Server, eng *alerts.Engine, args []string) (string, error) {
	var b strings.Builder
	o := ops.Ops{Srv: srv}
	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	need := func(n int) error {
		if len(args) < n+1 {
			return fmt.Errorf("%s needs %d argument(s)", args[0], n)
		}
		return nil
	}
	switch args[0] {
	case "help":
		return adminHelp, nil

	case "requests":
		reqs, err := srv.Store.ListEnrollRequests(ctx, wire.EnrollPending)
		if err != nil {
			return "", err
		}
		fmt.Fprintln(tw, "REQUEST\tID\tAGE\tINFO")
		for _, r := range reqs {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.RequestID, wire.FormatID(r.IdentityID),
				time.Since(r.CreatedAt).Round(time.Second), r.InfoJSON)
		}

	case "approve":
		if err := need(2); err != nil {
			return "", err
		}
		if err := o.Approve(ctx, console, args[1], strings.Join(args[2:], " ")); err != nil {
			return "", err
		}
		fmt.Fprintln(tw, "approved")

	case "reject":
		if err := need(1); err != nil {
			return "", err
		}
		if err := o.Reject(ctx, console, args[1]); err != nil {
			return "", err
		}
		fmt.Fprintln(tw, "rejected")

	case "list":
		ids, err := srv.Store.ListIdentities(ctx, "")
		if err != nil {
			return "", err
		}
		fmt.Fprintln(tw, "ID\tNAME\tONLINE\tLAST SEEN\tCERT UNTIL\tREVOKED")
		for _, i := range ids {
			seen := "never"
			if i.LastSeen != nil {
				seen = time.Since(*i.LastSeen).Round(time.Second).String() + " ago"
			}
			fmt.Fprintf(tw, "%s\t%s\t%t\t%s\t%s\t%t\n", i.ID, i.Name, srv.Hub.Online(i.ID),
				seen, i.NotAfter.Format(time.DateOnly), i.Revoked)
		}

	case "revoke":
		if err := need(1); err != nil {
			return "", err
		}
		id, err := findID(ctx, srv, args[1])
		if err != nil {
			return "", err
		}
		if err := o.Revoke(ctx, console, id); err != nil {
			return "", err
		}
		fmt.Fprintln(tw, "revoked", id)

	case "rename":
		if err := need(2); err != nil {
			return "", err
		}
		id, err := findID(ctx, srv, args[1])
		if err != nil {
			return "", err
		}
		if err := o.Rename(ctx, console, id, strings.Join(args[2:], " ")); err != nil {
			return "", err
		}
		fmt.Fprintln(tw, "renamed")

	case "settings":
		if err := need(2); err != nil {
			return "", err
		}
		id, err := findID(ctx, srv, args[1])
		if err != nil {
			return "", err
		}
		msg, err := o.SetSettings(ctx, console, id, strings.Join(args[2:], " "))
		if err != nil {
			return "", err
		}
		fmt.Fprintln(tw, msg)

	case "update-add":
		if err := need(1); err != nil {
			return "", err
		}
		f, err := os.Open(args[1])
		if err != nil {
			return "", err
		}
		defer f.Close()
		u, err := o.AddUpdate(ctx, console, f)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(tw, "added %s %s, %d bytes, sha256 %s\n", u.Kind, u.Version, u.Size, u.SHA256)

	case "events":
		dev := ""
		if len(args) > 1 {
			id, err := findID(ctx, srv, args[1])
			if err != nil {
				return "", err
			}
			dev = id
		}
		evs, err := srv.Store.RecentEvents(ctx, dev, 50)
		if err != nil {
			return "", err
		}
		fmt.Fprintln(tw, "TIME\tDEVICE\tSEVERITY\tKIND\tDETAIL")
		for i := len(evs) - 1; i >= 0; i-- {
			e := evs[i]
			fmt.Fprintf(tw, "%s\t%.8s\t%s\t%s\t%s\n", e.TS.Local().Format(time.DateTime), e.DeviceID, e.Severity, e.Kind, e.DetailJSON)
		}

	case "alerts":
		as, err := srv.Store.RecentAlerts(ctx, len(args) < 2 || args[1] != "all", 50)
		if err != nil {
			return "", err
		}
		fmt.Fprintln(tw, "RAISED\tSEVERITY\tDEVICE\tTEXT\tCLEARED")
		for _, a := range as {
			cl := ""
			if a.ClearedAt != nil {
				cl = a.ClearedAt.Local().Format(time.DateTime)
			}
			fmt.Fprintf(tw, "%s\t%s\t%.8s\t%s\t%s\n", a.RaisedAt.Local().Format(time.DateTime), a.Severity, a.DeviceID, a.Text, cl)
		}

	case "test-alert":
		res := eng.Test(ctx)
		if len(res) == 0 {
			fmt.Fprintln(tw, "no alert channels configured (the dashboard always works)")
		}
		for name, err := range res {
			status := "sent"
			if err != nil {
				status = "FAILED: " + err.Error()
			}
			fmt.Fprintf(tw, "%s\t%s\n", name, status)
		}

	case "storage":
		info, err := srv.StorageInfo()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(tw, "used %.1f%%, free %d of %d GB\n", info.UsedPct, info.Free>>30, info.Total>>30)

	case "admins":
		names, err := srv.Store.ListAdmins(ctx)
		if err != nil {
			return "", err
		}
		for _, n := range names {
			fmt.Fprintln(tw, n)
		}

	case "admin-add":
		if err := need(1); err != nil {
			return "", err
		}
		pw, err := web.AddAdmin(ctx, srv.Store, args[1])
		if err != nil {
			return "", err
		}
		if err := srv.Store.Audit(ctx, console, "admin added or password reset", "", args[1]); err != nil {
			return "", err
		}
		fmt.Fprintf(tw, "password for %s: %s\n(change it on the Account page)\n", args[1], pw)

	case "admin-remove":
		if err := need(1); err != nil {
			return "", err
		}
		if err := srv.Store.DeleteAdmin(ctx, args[1]); err != nil {
			return "", err
		}
		if err := srv.Store.Audit(ctx, console, "admin removed", "", args[1]); err != nil {
			return "", err
		}
		fmt.Fprintln(tw, "removed")

	case "audit":
		es, err := srv.Store.RecentAudit(ctx, 50)
		if err != nil {
			return "", err
		}
		fmt.Fprintln(tw, "TIME\tWHO\tACTION\tDEVICE\tDETAIL")
		for _, e := range slices.Backward(es) {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%.8s\t%s\n", e.TS.Local().Format(time.DateTime), e.Who, e.Action, e.DeviceID, e.Detail)
		}

	default:
		return "", fmt.Errorf("unknown command %q\n%s", args[0], adminHelp)
	}
	tw.Flush()
	return b.String(), nil
}
