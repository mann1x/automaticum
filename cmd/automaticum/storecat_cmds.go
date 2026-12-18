package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"net/url"
	"os"
)

// storeCat writes a blob's content to stdout, read through the daemon. A
// deduplicated blob's file holds only the list of its chunks (D166), so
// `zstd -d` on it gives nothing; this reads any blob whole. The store is
// never opened here: a second process opening it would remove the daemon's
// writes in progress.
func storeCat(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("store cat", flag.ExitOnError)
	_, dial := addClient(fs)
	rest := parse(fs, args)
	if len(rest) != 1 {
		return errors.New("usage: automaticum store cat <hash>")
	}
	c, err := dial()
	if err != nil {
		return err
	}
	resp, err := c.open(ctx, "GET", "/v1/blobs/"+url.PathEscape(rest[0]), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(os.Stdout, resp.Body)
	return err
}
