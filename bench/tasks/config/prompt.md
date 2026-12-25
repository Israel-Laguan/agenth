Parse the config format

Add ParseConfig(text string) (map[string]string, error) in config.go, in package main like main.go. It must follow the format described in FORMAT.md, which is already in the workspace. Do not change FORMAT.md. Use only the standard library.

Done when:
- config.go defines ParseConfig and follows every rule in FORMAT.md.
- config_test.go tests each rule and go test passes.
