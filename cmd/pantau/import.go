package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/andrianjunior8/pantau/internal/kuma"
)

const importUsage = "usage: pantau import kuma [-out pantau.yaml] <path to kuma.db>"

// runImport converts an Uptime Kuma database into a config file plus a .env
// file for its secrets. It never overwrites existing files.
func runImport(args []string, report io.Writer) error {
	if len(args) == 0 || args[0] != "kuma" {
		return errors.New(importUsage)
	}
	fs := flag.NewFlagSet("import kuma", flag.ExitOnError)
	out := fs.String("out", "pantau.yaml", "config file to write; secrets go to a .env file next to it")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New(importUsage)
	}

	src, err := kuma.Read(context.Background(), fs.Arg(0))
	if err != nil {
		return err
	}
	res := kuma.Convert(src)
	if len(res.File.Monitors) == 0 {
		printImportReport(report, res)
		return errors.New("nothing to import: no monitor could be converted")
	}
	yamlText, err := res.File.YAML(time.Now())
	if err != nil {
		return err
	}
	if err := kuma.Validate(yamlText, res.Env); err != nil {
		return err
	}

	envPath := strings.TrimSuffix(*out, filepath.Ext(*out)) + ".env"
	files := []outputFile{{path: *out, data: yamlText, perm: 0o644}}
	if len(res.Env) > 0 {
		files = append(files, outputFile{path: envPath, data: kuma.EnvFile(res.Env), perm: 0o600})
	}
	if err := writeNewFiles(files); err != nil {
		return err
	}

	fmt.Fprintf(report, "Imported %d monitors and %d notifiers into %s.\n",
		len(res.File.Monitors), len(res.File.Notifiers), *out)
	if len(res.Env) > 0 {
		fmt.Fprintf(report, "Secrets are in %s. Keep it private and out of Git; load it with\n"+
			"`docker run --env-file %s` or `EnvironmentFile=` in systemd.\n", envPath, filepath.Base(envPath))
	}
	printImportReport(report, res)
	return nil
}

func printImportReport(w io.Writer, res *kuma.Result) {
	if len(res.Skipped) > 0 {
		fmt.Fprintf(w, "\nSkipped %d:\n", len(res.Skipped))
		for _, s := range res.Skipped {
			fmt.Fprintf(w, "  %s %q: %s\n", s.Kind, s.Name, s.Reason)
		}
	}
	if len(res.Warnings) > 0 {
		fmt.Fprintf(w, "\nCheck %d:\n", len(res.Warnings))
		for _, warning := range res.Warnings {
			fmt.Fprintf(w, "  %s\n", warning)
		}
	}
}

type outputFile struct {
	path string
	data []byte
	perm os.FileMode
}

// writeNewFiles writes every file, or none if any already exists.
func writeNewFiles(files []outputFile) error {
	for _, f := range files {
		if _, err := os.Stat(f.path); err == nil {
			return fmt.Errorf("%s already exists; move it away or choose another -out", f.path)
		}
	}
	for _, f := range files {
		file, err := os.OpenFile(f.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.perm)
		if err != nil {
			return err
		}
		_, err = file.Write(f.data)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	return nil
}
