package ansible

// UnitCommand builds the same command without looking up an executable or
// inheriting the service account's environment.
func (c PlaybookCall) UnitCommand() ([]string, []string, error) {
	env, err := c.env()
	if err != nil {
		return nil, nil, err
	}
	env = append(env, "HOME=/tmp/home", "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "TMPDIR=/tmp",
		"ANSIBLE_LOCAL_TEMP=/tmp/ansible", "ANSIBLE_LOG_PATH=/dev/null")
	return append([]string{"/usr/bin/ansible-playbook"}, c.args()...), env, nil
}
