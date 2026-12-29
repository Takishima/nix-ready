package cache

import "strings"

type netrcEntry struct {
	machine               string
	anyMachine            bool
	login, password       string
	hasLogin, hasPassword bool
}

type netrcToken int

const (
	netrcEnd netrcToken = iota
	netrcLiteral
	netrcMachine
	netrcDefault
	netrcAccount
	netrcLogin
	netrcPassword
	netrcMacdef
	netrcJunk
)

var netrcKeywords = map[string]netrcToken{
	"machine":  netrcMachine,
	"default":  netrcDefault,
	"account":  netrcAccount,
	"login":    netrcLogin,
	"password": netrcPassword,
	"macdef":   netrcMacdef,
}

type netrcLexer struct {
	rest string
}

// parseNetrc reads the file as curl does, which Nix hands it to. A syntax error ends the list:
// https://github.com/curl/curl/blob/curl-8_23_0/lib/netrc.c
func parseNetrc(text string) []netrcEntry {
	lexer := netrcLexer{withoutCommentLines(text)}
	var (
		entries []netrcEntry
		entry   *netrcEntry
	)
	for {
		token, _, ok := lexer.next(false)
		if !ok {
			return entries
		}
		switch token {
		case netrcEnd, netrcMachine, netrcDefault, netrcMacdef:
			if entry != nil {
				entries = append(entries, *entry)
				entry = nil
			}
		}
		switch token {
		case netrcEnd:
			return entries
		case netrcMachine:
			machine, isLiteral, ok := lexer.literal()
			if !ok {
				return entries
			}
			if isLiteral {
				entry = &netrcEntry{machine: machine}
			}
		case netrcDefault:
			entry = &netrcEntry{anyMachine: true}
		case netrcAccount, netrcLogin, netrcPassword:
			value, isLiteral, ok := lexer.literal()
			if !ok {
				return entries
			}
			if entry == nil || !isLiteral {
				continue
			}
			switch token {
			case netrcLogin:
				entry.login, entry.hasLogin = value, true
			case netrcPassword:
				entry.password, entry.hasPassword = value, true
			}
		case netrcMacdef:
			lexer.skipToEmptyLine()
		}
	}
}

// findLogin stops at the first entry for the host that has a login or a password, as curl does,
// which sends neither when both are empty.
func findLogin(entries []netrcEntry, host string) (login, password string, found bool) {
	for _, entry := range entries {
		forHost := entry.anyMachine || strings.EqualFold(entry.machine, host)
		if forHost && (entry.hasLogin || entry.hasPassword) {
			return entry.login, entry.password, entry.login != "" || entry.password != ""
		}
	}
	return "", "", false
}

func withoutCommentLines(text string) string {
	var kept strings.Builder
	for line := range strings.SplitAfterSeq(text, "\n") {
		line = strings.TrimLeft(line, " \t")
		if !strings.HasPrefix(line, "#") {
			kept.WriteString(line)
		}
	}
	return kept.String()
}

func (l *netrcLexer) literal() (value string, isLiteral, ok bool) {
	token, value, ok := l.next(true)
	return value, token == netrcLiteral, ok
}

// next reports ok as false for what curl calls a syntax error.
func (l *netrcLexer) next(wantLiteral bool) (token netrcToken, literal string, ok bool) {
	l.skipBlanks()
	switch {
	case l.rest == "":
		return netrcEnd, "", true
	case l.rest[0] == '"':
		literal, ok = l.quoted()
		return netrcLiteral, literal, ok
	}
	end := strings.IndexAny(l.rest, " \t\r\n")
	if end < 0 {
		end = len(l.rest)
	}
	word := l.rest[:end]
	l.rest = l.rest[end:]
	if wantLiteral {
		return netrcLiteral, word, true
	}
	if keyword, found := netrcKeywords[strings.ToLower(word)]; found {
		return keyword, "", true
	}
	return netrcJunk, "", word != ""
}

func (l *netrcLexer) skipBlanks() {
	for l.rest != "" {
		l.rest = strings.TrimLeft(strings.TrimLeft(l.rest, " \t"), "\r")
		if !strings.HasPrefix(l.rest, "\n") {
			return
		}
		l.rest = l.rest[1:]
	}
}

func (l *netrcLexer) quoted() (literal string, ok bool) {
	var unescaped strings.Builder
	escaped := false
	for i := 1; i < len(l.rest); i++ {
		c := l.rest[i]
		switch {
		case escaped:
			escaped = false
			switch c {
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			}
		case c == '\\':
			escaped = true
			continue
		case c == '"':
			l.rest = l.rest[i+1:]
			return unescaped.String(), true
		}
		unescaped.WriteByte(c)
	}
	l.rest = ""
	return "", false
}

func (l *netrcLexer) skipToEmptyLine() {
	for {
		newline := strings.IndexByte(l.rest, '\n')
		if newline < 0 {
			l.rest = ""
			return
		}
		l.rest = strings.TrimLeft(l.rest[newline+1:], "\r")
		if strings.HasPrefix(l.rest, "\n") {
			return
		}
	}
}
