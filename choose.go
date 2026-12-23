package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// The screen that asks how Gemini should reach this computer: at the first start, and for "geminipc setup".

type choice struct {
	name  string
	about string // indented lines
	mode  string // of settings.Connection
	// run sets it up. It returns errBack when the user wants to see the choices again.
	run func(s settings, input *bufio.Scanner) error
}

var errBack = errors.New("back to the choices")

const setupCommands = "To sign in with Google, run geminipc setup hosted. To use your own domain, run geminipc setup with an address on it, such as geminipc setup pc.example.com"

func choices(s settings) []choice {
	where := "on geminipc's domain."
	if relay := s.nextRelay(); !sameRelay(relay, relayURL) {
		where = "from " + visible(relay) + ".\n    "
	}
	return []choice{
		{
			name: "Sign in with Google (easiest)",
			about: "     A permanent address " + where + " You don't need a Cloudflare account.\n" +
				"     The sign-in server stores your email address, Google account ID and computer\n" +
				"     name. It doesn't receive your commands or files.\n",
			mode: hosted,
			run:  func(s settings, _ *bufio.Scanner) error { return login(s, s.nextRelay()) },
		},
		{
			name: "Your own domain",
			about: "     A permanent address such as pc.example.com. You need a domain on Cloudflare.\n" +
				"     The free plan is enough. No geminipc server is involved.\n",
			mode: own,
			run:  chooseOwnDomain,
		},
	}
}

// choose shows the choices until one is set up.
func choose(s settings, in io.Reader) error {
	all := choices(s)
	current := ""
	if !s.nothingChosen() && s.checkConnection() == nil && s.address() != "" {
		current = s.connectionMode()
	}
	var numbers []string
	for i := range all {
		numbers = append(numbers, fmt.Sprint(i+1))
	}
	last := len(numbers) - 1
	enter := "Enter " + strings.Join(numbers[:last], ", ") + " or " + numbers[last]

	input := bufio.NewScanner(in)
	for {
		fmt.Printf("\n  %s   Setup\n\n  How should Gemini reach this computer?\n"+
			"  Every way goes through Cloudflare, which handles the traffic unencrypted.\n", accent("geminipc"))
		for i, c := range all {
			mark := ""
			if c.mode == current {
				mark = "   " + styled("1;32", "In use: "+visible(s.address()))
			}
			fmt.Printf("\n  %s  %s%s\n%s", numbers[i], styled("1", c.name), mark, c.about)
		}
		var picked *choice
		for picked == nil {
			fmt.Printf("\n  %s: ", enter)
			if !input.Scan() {
				return noAnswer()
			}
			for i := range all {
				if strings.TrimSpace(input.Text()) == numbers[i] {
					picked = &all[i]
				}
			}
		}
		if err := picked.run(s, input); !errors.Is(err, errBack) {
			return err
		}
	}
}

func noAnswer() error {
	fmt.Println()
	return errors.New("nothing was chosen. " + setupCommands)
}

func chooseOwnDomain(s settings, input *bufio.Scanner) error {
	if hasCertificate() {
		fmt.Print("\n  cloudflared is already signed in on this computer. Use an address on the domain you picked then.\n")
	} else {
		fmt.Print("\n  After you enter the address, your browser opens Cloudflare. Sign in and pick the domain of the address.\n")
	}
	if s.Own.complete() {
		fmt.Printf("  The address you set up before is %s.\n", s.Own.Address)
	}
	fmt.Println("  To go back, press Enter without an address.")
	for {
		fmt.Print("\n  Address for this computer, such as pc.example.com: ")
		if !input.Scan() {
			return noAnswer()
		}
		address := strings.ToLower(strings.TrimSpace(input.Text()))
		if address == "" {
			return errBack
		}
		if err := checkAddress(address); err != nil {
			fmt.Printf("  %v.\n", err)
			continue
		}
		return setupOwnDomain(address)
	}
}

// setupCmd is "geminipc setup", which shows the choices, or "geminipc setup" with a choice.
func setupCmd(args []string) error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	switch {
	case len(args) == 0:
		err = choose(s, os.Stdin)
	case strings.EqualFold(strings.TrimSpace(args[0]), hosted):
		err = login(s, s.nextRelay())
	default:
		if err = setupOwnDomain(args[0]); errors.Is(err, errNoAddress) {
			err = fmt.Errorf("%w. To sign in with Google, run geminipc setup hosted. To see the choices, run geminipc setup", err)
		}
	}
	if err == nil {
		fmt.Println(savedNote)
	}
	return err
}
