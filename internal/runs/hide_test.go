package runs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// madeUpKey has the form of a private key block and nothing else: its
// lines are base64 of plain words, not a key.
const madeUpKey = "-----BEGIN OPENSSH PRIVATE KEY-----\n" +
	"bWFkZSB1cCBmb3IgYSB0ZXN0LCBub3QgYSBrZXkgYXQgYWxsLCBsaW5lIG9uZQ==\n" +
	"bWFkZSB1cCBmb3IgYSB0ZXN0LCBub3QgYSBrZXkgYXQgYWxsLCBsaW5lIHR3bw==\n" +
	"-----END OPENSSH PRIVATE KEY-----\n"

// hideWrites passes writes through one keyHider, then flushes it.
func hideWrites(writes ...string) string {
	var h keyHider
	var b strings.Builder
	for _, w := range writes {
		b.Write(h.write([]byte(w)))
	}
	b.Write(h.flush())
	return b.String()
}

// hideChunks passes text through one keyHider in writes of every size up
// to 7 bytes, so it arrives cut at every point.
func hideChunks(text string) string {
	var writes []string
	for size := 1; text != ""; size = size%7 + 1 {
		n := min(size, len(text))
		writes = append(writes, text[:n])
		text = text[n:]
	}
	return hideWrites(writes...)
}

// keyLines reports which lines of madeUpKey s holds, in whole or in part
// of more than its first few bytes.
func keyLines(s string) []string {
	var found []string
	for line := range strings.Lines(madeUpKey) {
		line = strings.TrimSuffix(line, "\n")
		if strings.Contains(s, line) || strings.Contains(s, line[:16]) || strings.Contains(s, line[len(line)-16:]) {
			found = append(found, line)
		}
	}
	return found
}

// Acceptance: a private key block becomes one line, however the
// output is cut into writes, including two writes that split a line of
// it.
func TestKeyHiderHidesABlockCutAnywhere(t *testing.T) {
	text := "TASK [Show the key] ***\nchanged: [web-1]\n" + madeUpKey + "after the key\n" + recapLine
	want := "TASK [Show the key] ***\nchanged: [web-1]\n" + HiddenKeyLine + "\nafter the key\n" + recapLine
	for i := range len(text) + 1 {
		if got := hideWrites(text[:i], text[i:]); got != want {
			t.Fatalf("cut at %d: got %q, want %q", i, got, want)
		}
	}
	if got := hideChunks(text); got != want {
		t.Errorf("small writes: got %q, want %q", got, want)
	}
	// One write per byte.
	writes := strings.Split(text, "")
	if got := hideWrites(writes...); got != want {
		t.Errorf("one byte a write: got %q, want %q", got, want)
	}
}

const recapLine = "web-1 : ok=1    changed=1    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0\n"

func TestKeyHiderForms(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"no key", "a\nb\r\nc", "a\nb\r\nc"},
		{"lines that end in CR LF", "a\r\n" + strings.ReplaceAll(madeUpKey, "\n", "\r\n") + "b\r\n", "a\r\n" + HiddenKeyLine + "\nb\r\n"},
		// Ansible prints a variable with its line breaks as \n, on one line.
		{"on one line, as Ansible prints a variable",
			"ok: [web-1] => {\n    \"msg\": \"" + strings.ReplaceAll(strings.TrimSuffix(madeUpKey, "\n"), "\n", `\n`) + "\"\n}\n",
			"ok: [web-1] => {\n" + HiddenKeyLine + "\n}\n"},
		// The default callback prints stdout_lines one to a line.
		{"one quoted line each",
			"    \"stdout_lines\": [\n" + quoteLines(madeUpKey) + "    ]\n",
			"    \"stdout_lines\": [\n" + HiddenKeyLine + "\n    ]\n"},
		{"two blocks", madeUpKey + "between\n" + madeUpKey, HiddenKeyLine + "\nbetween\n" + HiddenKeyLine + "\n"},
		{"no label", "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n", HiddenKeyLine + "\n"},
		{"encrypted", "-----BEGIN ENCRYPTED PRIVATE KEY-----\nAAAA\n-----END ENCRYPTED PRIVATE KEY-----\n", HiddenKeyLine + "\n"},
		{"RSA", "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\n\nAAAA\n-----END RSA PRIVATE KEY-----\nx\n", HiddenKeyLine + "\nx\n"},
		{"EC", "-----BEGIN EC PRIVATE KEY-----\nAAAA\n-----END EC PRIVATE KEY-----\n", HiddenKeyLine + "\n"},
		{"PGP", "-----BEGIN PGP PRIVATE KEY BLOCK-----\n\nAAAA\n=AbCd\n-----END PGP PRIVATE KEY BLOCK-----\n", HiddenKeyLine + "\n"},
		// Public keys and certificates are not secret.
		{"a certificate", "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n", "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"},
		{"a public key", "-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n", "-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n"},
		{"an END line alone", "-----END RSA PRIVATE KEY-----\n", "-----END RSA PRIVATE KEY-----\n"},
		// Output that ends inside a block, as when Ansible is stopped.
		{"cut off inside the block", "a\n-----BEGIN RSA PRIVATE KEY-----\nAAAA", "a\n" + HiddenKeyLine + "\n"},
		{"cut off on the END line", "-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY----- and", HiddenKeyLine + "\n"},
		{"a last line with no line ending", "a\nno line ending", "a\nno line ending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hideWrites(tc.in); got != tc.want {
				t.Errorf("one write: got %q, want %q", got, tc.want)
			}
			if got := hideChunks(tc.in); got != tc.want {
				t.Errorf("small writes: got %q, want %q", got, tc.want)
			}
		})
	}
}

func quoteLines(s string) string {
	var b strings.Builder
	for line := range strings.Lines(s) {
		b.WriteString(`        "` + strings.TrimSuffix(line, "\n") + "\",\n")
	}
	return b.String()
}

// Acceptance: a BEGIN line with no END line hides the rest of the
// output up to 64 KiB, counted from its marker, and then stops hiding.
func TestKeyHiderStopsHidingAfter64KiB(t *testing.T) {
	if maxKeyBlock != 65536 {
		t.Fatalf("a block hides at most %d bytes, want 65536", maxKeyBlock)
	}
	var block strings.Builder
	block.WriteString("-----BEGIN RSA PRIVATE KEY-----\n")
	for i := 0; block.Len() < 3*maxKeyBlock; i++ {
		block.WriteString(strings.Repeat(string(rune('A'+i%26)), 63) + "\n")
	}
	text := "before\n" + block.String() + "after\n"
	want := "before\n" + HiddenKeyLine + "\n" + block.String()[65536:] + "after\n"
	cuts := []int{0, 1, 7, 8, 9, 40}
	for i := 7 + 65536 - 70; i < 7+65536+70; i++ {
		cuts = append(cuts, i)
	}
	for i := 0; i < len(text); i += 997 {
		cuts = append(cuts, i)
	}
	for _, i := range cuts {
		if got := hideWrites(text[:i], text[i:]); got != want {
			t.Fatalf("cut at %d: got %d bytes starting %q, want %d bytes starting %q",
				i, len(got), got[:min(len(got), 60)], len(want), want[:60])
		}
	}
	if got := hideChunks(text); got != want {
		t.Errorf("small writes: got %d bytes, want %d", len(got), len(want))
	}

	// An END line after the limit ends no block: it is passed on.
	late := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat("A", maxKeyBlock) + "\n-----END RSA PRIVATE KEY-----\nafter\n"
	if got, want := hideWrites(late), HiddenKeyLine+"\n"+late[maxKeyBlock:]; got != want {
		t.Errorf("an END line past the limit: got %q, want %q", got[:min(len(got), 80)], want[:min(len(want), 80)])
	}
}

// A line that has not ended is held only while it could still hold a
// BEGIN marker whose line is hidden whole: past maxHeldLine bytes it is
// passed on as it arrives, and a key on it then starts a line of its own.
func TestKeyHiderPassesOnALongLine(t *testing.T) {
	if maxHeldLine != 1024 {
		t.Fatalf("the start of a line held is %d bytes, want 1024", maxHeldLine)
	}
	var h keyHider
	var got strings.Builder
	chunk := strings.Repeat("x", 32<<10)
	for range 32 {
		got.Write(h.write([]byte(chunk)))
	}
	if held := 32*len(chunk) - got.Len(); held != 0 {
		t.Fatalf("1 MiB into a line, %d bytes of it are held", held)
	}
	got.Write(h.write([]byte("y-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\nafter\n")))
	got.Write(h.flush())
	if want := strings.Repeat(chunk, 32) + "y\n" + HiddenKeyLine + "\nafter\n"; got.String() != want {
		t.Errorf("got %d bytes ending %q, want %d bytes", got.Len(), got.String()[max(0, got.Len()-60):], len(want))
	}
}

// rsaBlock is the markers of a key block around a line that is not a key.
const rsaBlock = "-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\n"

// The text before a BEGIN marker is hidden with the block when it is at
// most maxHeldLine bytes, and kept as a line of its own when it is longer,
// however the output is cut.
func TestKeyHiderHidesTheStartOfABeginLine(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
	}{
		{"1024 bytes before the marker", strings.Repeat("p", maxHeldLine) + rsaBlock + "after\n", HiddenKeyLine + "\nafter\n"},
		{"1025 bytes before the marker", "a\n" + strings.Repeat("p", maxHeldLine+1) + rsaBlock + "after\n",
			"a\n" + strings.Repeat("p", maxHeldLine+1) + "\n" + HiddenKeyLine + "\nafter\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i := range len(tc.in) + 1 {
				if got := hideWrites(tc.in[:i], tc.in[i:]); got != tc.want {
					t.Fatalf("cut at %d: got %q, want %q", i, got, tc.want)
				}
			}
			if got := hideChunks(tc.in); got != tc.want {
				t.Errorf("small writes: got %q, want %q", got, tc.want)
			}
		})
	}
}

// Past its first maxHeldLine bytes, a line under way is held back only
// where its end could start a BEGIN marker.
func TestKeyHiderHoldsOnlyAMarkerStart(t *testing.T) {
	long := strings.Repeat("x", maxHeldLine+1)
	for _, tc := range []struct{ name, in, held string }{
		{"a short line", "short", "short"},
		{"1024 bytes", long[1:], long[1:]},
		{"1025 bytes", long, ""},
		{"a dash", long + "-", "-"},
		{"the start of BEGIN", long + "-----BEG", "-----BEG"},
		{"a label", long + "-----BEGIN RSA PRIV", "-----BEGIN RSA PRIV"},
		{"dashes then a marker start", long + "--- -----BEGIN ", "-----BEGIN "},
		{"lower case", long + "-----BEGIN rsa", ""},
		{"not BEGIN", long + "-----END RSA", ""},
		{"too far from its start", long + "-----BEGIN " + strings.Repeat("A", maxMarker), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h keyHider
			got := string(h.write([]byte(tc.in)))
			if want := strings.TrimSuffix(tc.in, tc.held); got != want {
				t.Errorf("passed on %q, want %q", got[max(0, len(got)-40):], want[max(0, len(want)-40):])
			}
			if rest := string(h.flush()); rest != tc.held {
				t.Errorf("held %q, want %q", rest, tc.held)
			}
		})
	}
}

// Acceptance: output.log never holds a line of a key, even while its
// block is half written.
func TestOutputHidesAKeyBeforeTheLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "output.log")
	f, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	o := &output{log: f, grew: &signal{}}
	text := "TASK [Show the key] ***\n" + madeUpKey + "PLAY RECAP ***\n" + recapLine
	// Inside the key's second line.
	cut := strings.Index(text, "LCBsaW5lIHR3bw")
	if _, err := o.Write([]byte(text[:cut])); err != nil {
		t.Fatal(err)
	}
	half, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if string(half) != "TASK [Show the key] ***\n" {
		t.Errorf("between the writes, output.log holds %q", half)
	}
	if _, err := o.Write([]byte(text[cut:])); err != nil {
		t.Fatal(err)
	}
	if err := o.close(); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if found := keyLines(string(written)); len(found) != 0 || strings.Count(string(written), HiddenKeyLine) != 1 {
		t.Errorf("output.log holds %q, with key lines %q", written, found)
	}
	if hosts, ok := o.recap.Hosts(); !ok || hosts["web-1"].Changed != 1 {
		t.Errorf("summary %v %+v", ok, hosts)
	}
}
