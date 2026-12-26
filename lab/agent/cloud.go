package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// cloud is what the command of that name does: it stands in for a provider's
// API, with one account that may rent one machine.
//
//	cloud rent [SCRIPT]   start a new machine, which runs the script as root
//	cloud list
//	cloud return          give it back, its disk is gone
func cloud(args []string) error {
	path, body := "", io.Reader(nil)
	switch {
	case len(args) == 1 && (args[0] == "rent" || args[0] == "list" || args[0] == "return"):
		path = args[0]
	case len(args) == 2 && args[0] == "rent":
		f, err := os.Open(args[1])
		if err != nil {
			return err
		}
		defer f.Close()
		path, body = "rent", f
	default:
		return errors.New("usage: cloud rent [SCRIPT] | list | return")
	}
	provider := http.Client{Transport: outside.Transport, Timeout: 5 * time.Minute}
	r, err := provider.Post("http://lab/cloud/"+path, "", body)
	if err != nil {
		return errors.New("the provider does not answer")
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err == nil && r.StatusCode != http.StatusOK {
		err = errors.New(strings.TrimSpace(string(b)))
	}
	if err != nil {
		return err
	}
	fmt.Print(string(b))
	return nil
}
