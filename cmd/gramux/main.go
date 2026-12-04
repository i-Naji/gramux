// Command gramux connects Telegram accounts to agents.
package main

import (
	"fmt"
	"os"

	"github.com/i-Naji/gramux/internal/version"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println(version.Name, version.Version)
		return
	}
	fmt.Fprintln(os.Stderr, "usage: gramux version")
	os.Exit(1)
}
