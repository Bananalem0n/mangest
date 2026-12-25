# Recorded Ansible output

What `ansible all -m <module>` printed with `ANSIBLE_STDOUT_CALLBACK=json`,
Ansible core 2.21.4, on 2026-12-06. The stand-in `ansible`
in `ansibletest` prints these files so tests can reach failures this machine
cannot produce. Every host is named `web-1` and every address is
`192.0.2.10`, an address reserved for documentation. The first twelve digits
of each play and task id, which Ansible takes from the machine's network card,
are replaced by `02000000-0000`.

| File | Exit | How it was made |
|---|---|---|
| `ping-ok.json` | 0 | Real run against a `local` host |
| `ping-nopython.json` | 2 | Real run against a `local` host with `ansible_python_interpreter=/nonexistent/python3` |
| `ping-refused.json` | 4 | Real run against an `ssh` host, with a stand-in `ssh` first on `PATH` that prints OpenSSH's "Connection refused" line and exits 255. No connection was opened |
| `ping-denied.json` | 4 | Same, with OpenSSH's "Permission denied (publickey,password)." line |
| `ping-hostkey.json` | 4 | Same, with OpenSSH's "REMOTE HOST IDENTIFICATION HAS CHANGED" warning and "Host key verification failed." |
| `ping-timeout.json` | 4 | Same, with OpenSSH's "Operation timed out" line |
| `ping-timeout-linux.json` | 4 | Same, with the line OpenSSH prints on Linux, "Connection timed out". Made on 2026-12-07 for slice 2, as are the five below |
| `ping-noroute.json` | 4 | Same, with OpenSSH's "No route to host" line |
| `ping-noname.json` | 4 | Same, with OpenSSH's "Could not resolve hostname" line. The address is `web-1.example.invalid` here, because an IP address is never looked up |
| `ping-denied-publickey.json` | 4 | Same, with OpenSSH's "Permission denied (publickey)." line |
| `ping-toomany.json` | 4 | Same, with OpenSSH's "Too many authentication failures" disconnect lines |
| `ping-reset.json` | 4 | Same, with OpenSSH's "Connection reset by peer" lines: text mangest does not sort into a status |
| `id-notroot.json` | 0 | Real `command: id -u` against a `local` host, without privilege escalation |
| `id-root.json` | 0 | `id-notroot.json` with the user id changed to `0`. A passing sudo check cannot be produced here |
| `id-sudo-password.json` | 2 | Written by hand in the shape of `ping-nopython.json`: exit 2 and `msg` containing `sudo: a password is required`. No recording here was made by running sudo |
