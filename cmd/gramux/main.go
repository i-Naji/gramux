// Command gramux connects Telegram accounts to agents.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/i-Naji/gramux/internal/version"
)

const usage = `usage:
  gramux chats       list the chats of the scripted account
  gramux read CHAT   print a chat's messages, such as user:501
  gramux version
`

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "gramux:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	switch {
	case len(args) == 1 && args[0] == "chats":
		return listChats(ctx, out)
	case len(args) == 2 && args[0] == "read":
		return readChat(ctx, out, args[1])
	case len(args) == 1 && args[0] == "version":
		fmt.Fprintln(out, version.Name, version.Version)
		return nil
	}
	fmt.Fprint(out, usage)
	return errors.New("unknown command")
}
