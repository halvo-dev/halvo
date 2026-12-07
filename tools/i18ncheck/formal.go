package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type formalException struct{ File, Text, Reason string }

// Exceptions match a whole translation or mail-template line in one file.
// They never suppress a word globally or accept an environment override.
func (r *run) loadFormalExceptions() error {
	b, err := os.ReadFile(r.path("tools/i18ncheck/formal-exceptions.json"))
	if err != nil {
		return err
	}
	var entries []formalException
	if err := json.Unmarshal(b, &entries); err != nil {
		return err
	}
	r.formalExceptions = map[string]bool{}
	for _, e := range entries {
		if e.File == "" || e.Text == "" || strings.TrimSpace(e.Reason) == "" || informal(e.Text) == "" {
			return fmt.Errorf("invalid formal-address exception for %q", e.File)
		}
		key := e.File + "\n" + e.Text
		if _, ok := r.formalExceptions[key]; ok {
			return fmt.Errorf("duplicate formal-address exception for %q", e.File)
		}
		r.formalExceptions[key] = false
	}
	return nil
}

func (r *run) formalWord(file, text string) string {
	if word := informal(text); word != "" {
		key := file + "\n" + text
		if _, ok := r.formalExceptions[key]; ok {
			r.formalExceptions[key] = true
			return ""
		}
		return word
	}
	return ""
}
