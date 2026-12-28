//go:build !darwin

package main

func platformDesktop(root, mode string, selfCheck bool, port int, cfgPath string) (bool, error) {
	return false, nil
}
