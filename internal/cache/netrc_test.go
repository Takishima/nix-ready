package cache

import "testing"

func TestFindLogin(t *testing.T) {
	tests := []struct {
		name     string
		netrc    string
		login    string
		password string
		none     bool
	}{
		{name: "one line", netrc: "machine localhost login alice password secret\n", login: "alice", password: "secret"},
		{name: "one word a line", netrc: "machine localhost\nlogin alice\npassword secret\n", login: "alice", password: "secret"},
		{name: "CRLF line ends", netrc: "machine localhost login alice\r\npassword secret\r\n", login: "alice", password: "secret"},
		{name: "keywords and host in upper case", netrc: "MACHINE LOCALHOST LOGIN alice PASSWORD secret", login: "alice", password: "secret"},
		{name: "another host", netrc: "machine other login bob password nope\n", none: true},
		{name: "a host with a port", netrc: "machine localhost:80 login alice password secret\n", none: true},
		{
			name:     "the first entry for the host",
			netrc:    "machine other login bob password nope\nmachine localhost login alice password secret\nmachine localhost login carol password later\n",
			login:    "alice",
			password: "secret",
		},
		{name: "default", netrc: "machine other login bob password nope\ndefault login dora password fallback\n", login: "dora", password: "fallback"},
		{
			name:     "default before the host",
			netrc:    "default login dora password fallback\nmachine localhost login alice password secret\n",
			login:    "dora",
			password: "fallback",
		},
		{name: "a password alone", netrc: "machine localhost password secret\n", password: "secret"},
		{name: "a login alone", netrc: "machine localhost login alice\n", login: "alice"},
		{
			name:     "an entry with neither is passed over",
			netrc:    "machine localhost\nmachine localhost login alice password secret\n",
			login:    "alice",
			password: "secret",
		},
		{
			name:  "an entry with both empty ends the search",
			netrc: "machine localhost login \"\" password \"\"\nmachine localhost login alice password secret\n",
			none:  true,
		},
		{name: "account is skipped", netrc: "machine localhost login alice account acct password secret\n", login: "alice", password: "secret"},
		{name: "the last login and password of an entry", netrc: "machine localhost login alice login carol password secret password newer\n", login: "carol", password: "newer"},
		{name: "a keyword as a value", netrc: "machine localhost login password password login\n", login: "password", password: "login"},
		{name: "a keyword as a host", netrc: "machine default login alice password secret\n", none: true},
		{name: "quoted values", netrc: "machine localhost login \"alice smith\" password \"se cret\"\n", login: "alice smith", password: "se cret"},
		{name: "escapes in quotes", netrc: `machine localhost login alice password "a\"b\\c\td\qe"`, login: "alice", password: "a\"b\\c\tdqe"},
		{name: "a quoted keyword is no keyword", netrc: "machine localhost \"login\" alice password secret\n", password: "secret"},
		{name: "a quote inside a word", netrc: "machine localhost login alice password ab\"cd\n", login: "alice", password: "ab\"cd"},
		{name: "an open quote", netrc: "machine localhost login alice password \"open\n", none: true},
		{
			name:  "an open quote before the host's entry",
			netrc: "machine other login bob password \"open\nmachine localhost login alice password secret\n",
			none:  true,
		},
		{
			name:     "an open quote after the host's entry",
			netrc:    "machine localhost login alice password secret\nmachine other login bob password \"open\n",
			login:    "alice",
			password: "secret",
		},
		{name: "a comment line", netrc: "  # machine localhost login eve password stolen\nmachine localhost\n# between\nlogin alice password secret\n", login: "alice", password: "secret"},
		{name: "no comment after a value", netrc: "machine localhost login alice password #secret # login eve\n", login: "eve", password: "#secret"},
		{name: "a comment line inside quotes", netrc: "machine localhost login alice password \"multi\n#line\nx\"\n", login: "alice", password: "multi\nx"},
		{
			name:     "macdef up to an empty line",
			netrc:    "macdef init\nmachine localhost login mac password ro\n\nmachine localhost login alice password secret\n",
			login:    "alice",
			password: "secret",
		},
		{name: "macdef up to the end", netrc: "macdef init\nmachine localhost login mac password ro\n", none: true},
		{name: "macdef ends an entry", netrc: "machine localhost login alice macdef x\n\npassword secret\n", login: "alice"},
		{name: "values before any host", netrc: "login alice password secret\nmachine localhost\n", none: true},
		{name: "a value cut off by the end", netrc: "machine localhost login alice password", login: "alice"},
		{name: "a carriage return before a blank", netrc: "machine localhost\r login alice password secret\n", none: true},
		{name: "an empty value after a carriage return", netrc: "machine localhost login alice password\r secret\n", login: "alice"},
		{name: "an empty file", netrc: "", none: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			login, password, found := findLogin(parseNetrc(tt.netrc), "localhost")
			if found == tt.none || login != tt.login || password != tt.password {
				t.Errorf("findLogin gave %q, %q, %v; want %q, %q, %v", login, password, found, tt.login, tt.password, !tt.none)
			}
		})
	}
}
