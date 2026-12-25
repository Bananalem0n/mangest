# Recorded dry runs

What `ansible-playbook --check` printed, standard error merged into standard
output, Ansible core 2.21.4, on 2026-12-06, with the environment mangest
gives it (`ANSIBLE_STDOUT_CALLBACK=ansible.builtin.default`,
`ANSIBLE_NOCOLOR=1`, `ANSIBLE_CHECK_MODE_MARKERS=True`,
`ANSIBLE_DISPLAY_ARGS_TO_STDOUT=False`, `ANSIBLE_DISPLAY_OK_HOSTS=True`,
`ANSIBLE_DISPLAY_SKIPPED_HOSTS=True`, `ANSIBLE_NOCOWS=True`). The folder's
`ansible.cfg` asked for the opposite of each (`check_mode_markers = False`,
`display_args_to_stdout = True`, `display_ok_hosts = False`,
`display_skipped_hosts = False`, `stdout_callback = json`): the environment
won. Every run was real, against `local` hosts on this machine. The folder
the playbooks ran in is written as `/home/me/ops`.

| File | Hosts | Playbook | Files written for real |
|---|---|---|---|
| `dry-run.txt` | `localhost` | `site.yml` below | `forced.txt`, `sneaky.txt`, `twoline.txt`, `templated.txt`, `handler.txt` |
| `two-hosts.txt` | `h1`, `h2` | `more.yml` below | `play`, `block` and `odd` files for each host |

`Templated` printed `[CHECK MODE]` and still wrote its file.
`Odd ] [CHECK MODE` ran for real and printed the banner a dry task named
`Odd` prints.

`site.yml`, module arguments written here in flow style, with `inc.yml`
holding a forced `Included forced` and a plain `Included normal`, and role
`r` a forced `Role forced` and a plain `Role normal`:

```yaml
- name: Demo
  hosts: all
  gather_facts: true
  tasks:
    - name: Normal task
      ansible.builtin.copy: {content: "n\n", dest: "{{ out }}/normal.txt"}
    - name: Forced task
      ansible.builtin.copy: {content: "f\n", dest: "{{ out }}/forced.txt"}
      check_mode: false
      notify: Forced handler
    - name: Sneaky [CHECK MODE]
      ansible.builtin.copy: {content: "s\n", dest: "{{ out }}/sneaky.txt"}
      check_mode: false
    - name: |
        Two line
        name
      ansible.builtin.copy: {content: "t\n", dest: "{{ out }}/twoline.txt"}
      check_mode: false
    - name: Templated
      ansible.builtin.copy: {content: "x\n", dest: "{{ out }}/templated.txt"}
      check_mode: "{{ dry | default(false) }}"
    - name: Include
      ansible.builtin.include_tasks: inc.yml
    - name: Skipped forced
      ansible.builtin.debug: {msg: hi}
      check_mode: false
      when: false
  roles:
    - r
  handlers:
    - name: Forced handler
      ansible.builtin.copy: {content: "h\n", dest: "{{ out }}/handler.txt"}
      check_mode: false

- name: Free play
  hosts: all
  gather_facts: false
  strategy: free
  tasks:
    - name: Free forced
      ansible.builtin.debug: {msg: free}
      check_mode: false
```

`more.yml`:

```yaml
- name: Play forced
  hosts: all
  gather_facts: false
  check_mode: false
  tasks:
    - name: In a forced play
      ansible.builtin.copy: {content: "p\n", dest: "{{ out }}/{{ inventory_hostname }}-play.txt"}

- name: Blocks
  hosts: all
  gather_facts: false
  strategy: free
  tasks:
    - name: A forced block
      check_mode: false
      block:
        - name: In a forced block
          ansible.builtin.copy: {content: "b\n", dest: "{{ out }}/{{ inventory_hostname }}-block.txt"}
    - name: Looped forced
      ansible.builtin.debug: {msg: "{{ item }}"}
      loop: [1, 2]
      check_mode: false
    - name: "Odd ] [CHECK MODE"
      ansible.builtin.copy: {content: "o\n", dest: "{{ out }}/{{ inventory_hostname }}-odd.txt"}
      check_mode: false
```
