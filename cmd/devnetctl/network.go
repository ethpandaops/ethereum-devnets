package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// networkList is the -network flag: a network's name, such as
// pilot-devnet-1, its directory, or its network.yaml. It may be repeated.
type networkList []string

func (l *networkList) String() string     { return strings.Join(*l, ",") }
func (l *networkList) Set(v string) error { *l = append(*l, v); return nil }

// parseNetworkArgs parses args with fs plus -network, which may come before,
// between or after the other arguments. With many, -network may repeat and
// defaults to every network; without it, exactly one is required. It
// returns the network.yaml paths and the remaining arguments.
func parseNetworkArgs(fs *flag.FlagSet, args []string, many bool) (paths, rest []string, err error) {
	var networks networkList
	fs.Var(&networks, "network", "network name (such as pilot-devnet-1), directory or network.yaml")
	for {
		if err := fs.Parse(args); err != nil {
			return nil, nil, err
		}
		// After "--" everything is an argument, even what looks like a flag.
		if used := len(args) - fs.NArg(); used > 0 && args[used-1] == "--" {
			rest = append(rest, fs.Args()...)
			break
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		rest = append(rest, args[0])
		args = args[1:]
	}
	switch {
	case len(networks) == 0 && many:
		paths, err = filepath.Glob(filepath.Join("networks", "*", "*", "network.yaml"))
		// networks/ is empty between taking the last network down and creating
		// the next one.
		if err == nil && len(paths) == 0 && !exists(".sops.yaml") {
			err = errors.New("no networks/*/*/network.yaml; run devnetctl from the repository root")
		}
		return paths, rest, err
	case len(networks) == 0:
		return nil, nil, errors.New("-network is required, such as -network pilot-devnet-1")
	case len(networks) > 1 && !many:
		return nil, nil, errors.New("-network takes one network here")
	}
	for _, arg := range networks {
		p, err := networkPath(arg)
		if err != nil {
			return nil, nil, err
		}
		paths = append(paths, p)
	}
	return paths, rest, nil
}

// parseOneNetwork parses args for a command that takes one -network and no
// other arguments, and returns its network.yaml.
func parseOneNetwork(fs *flag.FlagSet, args []string) (string, error) {
	paths, rest, err := parseNetworkArgs(fs, args, false)
	if err != nil {
		return "", err
	}
	if len(rest) > 0 {
		return "", unexpected(rest)
	}
	return paths[0], nil
}

// unexpected rejects leftover arguments, which before -network existed
// named the network.
func unexpected(rest []string) error {
	return fmt.Errorf("unexpected argument %q; name the network with -network", rest[0])
}

func exitOn(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func usageExit() {
	fmt.Fprintln(os.Stderr, usage)
	os.Exit(2)
}
