package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// errCancelled ends setup before anything is written.
var errCancelled = errors.New("setup cancelled; nothing was written")

// prompter asks on the terminal.
type prompter struct {
	r   *bufio.Reader
	out io.Writer
}

func (c *cli) prompter() *prompter {
	if c.reader == nil {
		c.reader = bufio.NewReader(c.in)
	}
	return &prompter{c.reader, c.out}
}

// ask returns the answer, or def for an empty one. End of input cancels.
func (p *prompter) ask(q, def string) (string, error) {
	if def != "" {
		fmt.Fprintf(p.out, "%s [%s]: ", q, def)
	} else {
		fmt.Fprintf(p.out, "%s: ", q)
	}
	line, err := p.r.ReadString('\n')
	if err != nil && (line == "" || !errors.Is(err, io.EOF)) {
		fmt.Fprintln(p.out)
		return "", errCancelled
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return def, nil
	}
	return line, nil
}

// choose offers numbered options and returns the index chosen.
func (p *prompter) choose(q string, options []string, def int) (int, error) {
	fmt.Fprintln(p.out, q)
	for i, o := range options {
		fmt.Fprintf(p.out, "  %d) %s\n", i+1, o)
	}
	for range 3 {
		a, err := p.ask("Choose", strconv.Itoa(def+1))
		if err != nil {
			return 0, err
		}
		if n, err := strconv.Atoi(a); err == nil && n >= 1 && n <= len(options) {
			return n - 1, nil
		}
		fmt.Fprintf(p.out, "Answer with a number from 1 to %d.\n", len(options))
	}
	return 0, errors.New("no valid choice; setup stopped and nothing was written")
}

func (p *prompter) yes(q string, def bool) (bool, error) {
	d := "y/N"
	if def {
		d = "Y/n"
	}
	for range 3 {
		a, err := p.ask(q+" ("+d+")", "")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(a) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		fmt.Fprintln(p.out, "Answer y or n.")
	}
	return false, errors.New("no valid answer; setup stopped and nothing was written")
}

// askValid repeats a question until check accepts the answer.
func (p *prompter) askValid(q, def string, check func(string) error) (string, error) {
	for range 3 {
		a, err := p.ask(q, def)
		if err != nil {
			return "", err
		}
		if err := check(a); err != nil {
			fmt.Fprintln(p.out, err)
			continue
		}
		return a, nil
	}
	return "", errors.New("no valid answer; setup stopped and nothing was written")
}
