//go:build !linux && !darwin && !windows

package filetxn

func renameNoReplace(src, dst string) error {
	return linkNoReplace(src, dst)
}
