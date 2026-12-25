package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KilianSen/used/internal/apitls"
	"github.com/KilianSen/used/internal/apitoken"
	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/sysdir"
)

const tokenUsage = "usage: used token create NAME --scope read,workloads,restore | list | revoke NAME" //nolint:gosec // help text, no credentials

// cmdToken manages the tokens for the system daemon's TCP listener. It works
// on the file directly (admins only), so the daemon needn't be running.
func cmdToken(_ config.Config, args []string) error {
	if len(args) == 0 {
		return badUsage(tokenUsage, "")
	}
	var err error
	switch args[0] {
	case "create":
		err = tokenCreate(args[1:])
	case "list":
		err = tokenList(args[1:])
	case "revoke":
		err = tokenRevoke(args[1:])
	default:
		return badUsage(tokenUsage, fmt.Sprintf("unknown verb %q", args[0]))
	}
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("managing API tokens needs admin/root: use sudo or an elevated terminal (%w)", err)
	}
	return err
}

func tokenCreate(args []string) error {
	fl := flags("token create")
	scope := fl.String("scope", "", "what it may do, comma separated: read, workloads, restore")
	name, err := oneName(fl, args)
	if err != nil {
		return err
	}
	scopes, err := apitoken.ParseScopes(*scope)
	if err != nil {
		return badUsage(tokenUsage, "--scope: "+err.Error())
	}
	if err := checkSystemDir(); err != nil {
		return err
	}
	secret, err := apitoken.Create(apitoken.Path(), name, scopes, time.Now())
	if err != nil {
		return err
	}
	// Only the secret on stdout: TOKEN=$(used token create …).
	fmt.Println(secret)
	fmt.Fprintln(os.Stderr, "Shown only this once. Clients send it as \"Authorization: Bearer …\"; the used CLI takes it from USED_TOKEN.")
	crt := filepath.Join(config.SystemDir(), "api.crt")
	switch fp, err := apitls.Fingerprint(crt); {
	case err == nil:
		fmt.Fprintf(os.Stderr, "  certificate %s\n  fingerprint %s\n", crt, fp)
	case !errors.Is(err, fs.ErrNotExist):
		fmt.Fprintln(os.Stderr, "used: warning: certificate:", err)
	}
	return nil
}

func tokenList(args []string) error {
	fl := flags("token list")
	_ = fl.Parse(args)
	if fl.NArg() > 0 {
		return badUsage(tokenUsage, "")
	}
	tokens, err := apitoken.List(apitoken.Path())
	if err != nil {
		return err
	}
	if len(tokens) == 0 {
		fmt.Println(dim("no API tokens"))
	}
	for _, t := range tokens {
		var scopes []string
		for _, s := range t.Scopes {
			scopes = append(scopes, string(s))
		}
		fmt.Printf("%-20s %-24s %s\n", t.Name, strings.Join(scopes, ","), dim("created "+t.Created.Local().Format("2006-01-02 15:04")))
	}
	return nil
}

func tokenRevoke(args []string) error {
	name, err := oneName(flags("token revoke"), args)
	if err != nil {
		return err
	}
	if err := checkSystemDir(); err != nil {
		return err
	}
	if err := apitoken.Revoke(apitoken.Path(), name); err != nil {
		return err
	}
	fmt.Println("revoked", name)
	return nil
}

// checkSystemDir: the installer creates the directory, never we: one made by
// an ordinary user would stay theirs and the daemon would refuse it.
func checkSystemDir() error {
	dir := config.SystemDir()
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s doesn't exist: API tokens are for the system daemon (`used install --system`)", dir)
	}
	return sysdir.Check(dir)
}

// oneName parses args with flags before or after the single NAME (package
// flag stops at the first argument that isn't a flag).
func oneName(fl *flag.FlagSet, args []string) (string, error) {
	var names []string
	for {
		if err := fl.Parse(args); err != nil {
			return "", err
		}
		if fl.NArg() == 0 {
			break
		}
		names = append(names, fl.Arg(0))
		args = fl.Args()[1:]
	}
	if len(names) != 1 {
		return "", badUsage(tokenUsage, "")
	}
	return names[0], nil
}
