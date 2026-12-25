package ansible

// The unit has one output pipe. Skip leading warnings but keep the normal
// host count limit and connection-variable allowlist on the service side.
func ParseUnitInventory(out []byte) ([]ListedHost, error) {
	if i := jsonStart(out); i >= 0 {
		out = out[i:]
	}
	return parseList(out)
}

func CheckUnitInventory(call ListCall) error {
	_, err := fileSource(call)("")
	return err
}

func UnitListEnv(config string) []string {
	return listEnv(config, "/work/ro/none", "/work/ro/no-vault", "/tmp/ansible")
}

func UnitModuleEnv(config string) ([]string, error) {
	return moduleEnv(ModuleCall{File: &FileInventory{Config: config}})
}

func ParseUnitModule(out []byte, host string) *HostResult {
	return parseHostResult(out, host)
}
