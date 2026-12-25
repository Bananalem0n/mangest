package repos

import (
	"strings"
	"testing"
)

// Each case was read by ansible-inventory from Ansible core 2.21.4, with
// only the ini plugin enabled and unparsed inventories made fatal. ok is
// whether Ansible accepted the file, key whether a host or group in it
// then had a key file variable.
func TestINIInventory(t *testing.T) {
	for _, c := range []struct {
		name, text string
		ok, key    bool
	}{
		{"word in a value", "[all:vars]\nnote = ansible_private_key_file\n", true, false},
		{"quoted host setting", "[all]\nweb 'ansible_private_key_file=/example/id'\n", true, true},
		{"header without ]", "[all\nweb\n", false, false},
		{"plain group", "[web]\nweb-1\n", true, false},
		{"YAML read as INI", "all: {}\n", false, false},
		{"two words as a child", "[web:children]\nfoo bar\n", false, false},
		{"vars line without =", "[web]\nw\n[web:vars]\nfoo\n", false, false},
		{"unknown section type", "[web:other]\n", false, false},
		{"ranges", "web-[01:03]\nweb-[a:c]\n", true, false},
		{"range without end", "web-[1:]\n", false, false},
		{"range with unequal widths", "web-[01:3]\n", false, false},
		{"empty range", "web-[3:1]\n", true, false},
		{"host setting without =", "web ansible_host\n", false, false},
		{"commented setting", "web # ansible_private_key_file=/x\n", true, false},
		{"unclosed quote", "web 'unclosed\n", false, false},
		{"spaces around a header", "  [web]  \n w1\n", true, false},
		{"comment after a header", "[web] # comment\nw1\n", true, false},
		{"space in a header", "[we b]\n", false, false},
		{"key file among settings", "[web]\nweb-1 ansible_port=22 ansible_ssh_private_key_file=~/.ssh/id\n", true, true},
		{"key file in group vars", "[web]\nw\n[web:vars]\n ansible_ssh_private_key_file = /x\n", true, true},
		{"port", "web-1:2222\n", true, false},
		{"empty port", "web-1:\n", false, false},
		{"IPv6 with port", "[::1]:22\n", true, false},
		{"backslash at the end", "web\\\n", false, false},
		{"escapes in quotes", "web \"a=b\\\"c\" x=\"y\\z\"\n", true, false},
		{"zero step", "web-[1:5:0]\n", false, false},
		{"negative step", "web-[1:5:-1]\n", true, false},
		{"YAML start", "---\n", false, false},
		{"second range without :", "web-[1:2]-[a]\n", false, false},
		{"] before [", "a]1:2[b\n", true, false},
		{"letter range", "web-[a:Z]\n", true, false},
		{"space in a range", "web-[ 1:2]\n", false, false},
		{"bare word after a host", "web x\n", false, false},
		{"# inside a setting", "web ansible_private_key_file#=x\n", false, false},
		{"no-break space in a host name", "w\u00a0ansible_private_key_file=/x\n", true, false},
		{"quotes inside a word", "web 'a'b=c\n", true, false},
		{"underscore in a number", "web-[1_0:12]\n", true, false},
		{"undeclared child", "[web:children]\n# c\nfoo # c\n", false, false},
		{"escaped =", "web ansible_private_key_file\\=x=1\n", true, true},
		{"empty setting", "web \"\"\n", false, false},
		{"carriage return ends a line", "web\rweb2 ansible_private_key_file=/x\n", true, true},
		{"CRLF", "[web]\r\nw ansible_private_key_file=/x\r\n", true, true},
		{"vars of an undeclared group", "[web:vars]\nansible_private_key_file=/x\n", false, false},
		{"child declared later", "[web:children]\nfoo\n[foo]\nx\n", true, false},
		{"vars before the group", "[web:vars]\na=1\n[web]\nx\n", true, false},
		{"child with only vars", "[web:children]\nfoo\n[foo:vars]\na=1\n", false, false},
		{"vars, then used as a child", "[foo:vars]\na=1\n[web:children]\nfoo\n", false, false},
		{"children section declares", "[foo:children]\n[foo:vars]\na=1\n", true, false},
		{"own child", "[web:children]\nweb\n", false, false},
		{"loop of two", "[a:children]\nb\n[b:children]\na\n", false, false},
		{"all as a child", "[web:children]\nall\n", false, false},
		{"ungrouped as a child", "[web:children]\nungrouped\n", true, false},
		{"loop of three", "[a:children]\nb\n[b]\nx\n[b:children]\nc\n[c:children]\na\n", false, false},
		{"child of all", "[all:children]\nweb\n[web]\nx\n", true, false},
		{"vars, then children section", "[web:vars]\n[web:children]\n", true, false},
		{"range end before begin", "web[A:c]\n", false, false},
		{"hex in a range", "web-[0:0x10]\n", false, false},
		{"key file for all", "[all:vars]\nansible_private_key_file=/x\n", true, true},
		{"vars of ungrouped", "[ungrouped:vars]\na=1\n", true, false},
		{"empty children section", "[web]\nx ansible_ssh_private_key_file=/x\n[web:children]\n", true, true},
		{"chain declared at the end", "[web:children]\nfoo\n[foo:children]\nbar\n[bar]\n", true, false},
		{"same child twice", "[a:children]\nb\nb\n[b]\n", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			key, problem := iniInventory([]byte(c.text), true)
			if ok := problem == ""; ok != c.ok || key != c.key {
				t.Errorf("ok %v key %v (%q), want ok %v key %v", ok, key, problem, c.ok, c.key)
			}
			if problem != "" && (!strings.HasPrefix(problem, "line ") || strings.Contains(problem, "web")) {
				t.Errorf("problem %q should give a line and not repeat its text", problem)
			}
		})
	}
}

// Inside an inventory folder, another file may declare a group, so only
// the file's own mistakes count.
func TestINIInventoryInFolder(t *testing.T) {
	for _, text := range []string{
		"[web:vars]\na=1\n",
		"[web:children]\nfoo\n",
	} {
		if _, problem := iniInventory([]byte(text), false); problem != "" {
			t.Errorf("%q: %q, want no problem", text, problem)
		}
	}
	if _, problem := iniInventory([]byte("[web:children]\nweb\n"), false); problem != "line 2: "+iniLoop {
		t.Errorf("own child: %q", problem)
	}
}

// Each case was read by ansible-config from Ansible core 2.21.4 as the
// project's ansible.cfg.
func TestConfigProblem(t *testing.T) {
	for _, c := range []struct {
		name, text string
		ok         bool
		line       string
	}{
		{"header without ]", "[defaults\nx = 1\n", false, "line 1: "},
		{"plain", "[defaults]\nx = 1\n", true, ""},
		{"setting before a section", "x = 1\n", false, "line 1: "},
		{"section twice", "[defaults]\nx = 1\n[defaults]\n", false, "line 3: "},
		{"setting twice, any case", "[defaults]\nx = 1\nX = 2\n", false, "line 3: "},
		{"value on two lines", "[defaults]\nx = 1\n  continued line\n", true, ""},
		{"setting without a value", "[defaults]\nnovalue\n", false, "line 2: "},
		{"value without a name", "[defaults]\n= 1\n", false, "line 2: "},
		{"text after a header", "[defaults] trailing\nx=1\n", true, ""},
		{"DEFAULT twice", "[DEFAULT]\nx=1\n[DEFAULT]\ny=1\n", true, ""},
		{"setting twice across DEFAULT", "[DEFAULT]\nx=1\n[DEFAULT]\nx=1\n", false, "line 4: "},
		{"comments and blank lines", "# c\n; c\n[defaults]\nx = 1 ; c\n\n   \ny: 2\n", true, ""},
		{"continued after a blank line", "[defaults]\nx = 1\n\n  indented after blank\n", true, ""},
		{"less indented setting", "[defaults]\n  x = 1\n y = 2\n", true, ""},
		{"byte order mark", "\ufeff[defaults]\nx = 1\n", false, "line 1: "},
		{"empty header", "[]\nx=1\n", false, "line 1: "},
		{"[ in a setting name", "[defaults]\n[x=1\n", true, ""},
		{"continued after a comment", "[defaults]\nx = 1\n# c\n  y\n", true, ""},
		{"section twice, later", "[a]\n[b]\n[a]\n", false, "line 3: "},
		{"inline comment hides the =", "[defaults]\nx ;= 1\n", false, "line 2: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			problem := configProblem([]byte(c.text))
			if ok := problem == ""; ok != c.ok || !strings.HasPrefix(problem, c.line) {
				t.Errorf("problem %q, want ok %v at %q", problem, c.ok, c.line)
			}
		})
	}
}

func TestPySplitLines(t *testing.T) {
	got := pySplitLines("a\r\nb\rc\nd\x0be\u2028f\r\n\ng")
	want := []string{"a", "b", "c", "d", "e", "f", "", "g"}
	wantEqual(t, "lines", got, want)
	wantEqual(t, "no last newline", pySplitLines("a\n"), []string{"a"})
	if lines := pySplitLines(""); len(lines) != 0 {
		t.Errorf("empty: %q", lines)
	}
}
