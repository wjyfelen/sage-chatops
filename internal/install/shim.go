package install

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ShimName is the command the shim stands in for.
const ShimName = "lark-cli"

// The shim is a symbolic link named lark-cli that points at the installed
// sage-chatops binary; started under that name, the binary acts as
// `cli-guard`. Where the real lark-cli lives and which settings file to use
// are recorded next to the binary (ShimInfoPath), so no script is involved.

// ShimInfo is what the shim needs to know at run time.
type ShimInfo struct {
	Target string `json:"target"` // the real lark-cli
	Config string `json:"config"` // settings file
}

// ShimInfoPath is where the shim information of binary is stored.
func ShimInfoPath(binary string) string { return binary + ".shim.json" }

// ReadShimInfo reads the shim information stored for binary.
func ReadShimInfo(binary string) (ShimInfo, error) {
	var si ShimInfo
	raw, err := os.ReadFile(ShimInfoPath(binary))
	if err != nil {
		return si, err
	}
	if err := json.Unmarshal(raw, &si); err != nil {
		return si, fmt.Errorf("%s: %w", ShimInfoPath(binary), err)
	}
	if si.Target == "" {
		return si, fmt.Errorf("%s: no target recorded", ShimInfoPath(binary))
	}
	return si, nil
}

// IsShim reports whether path is a shim written by install: a symbolic link
// that resolves to a file named BinaryName.
func IsShim(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	target, err := filepath.EvalSymlinks(path)
	return err == nil && filepath.Base(target) == BinaryName
}

// planShim finds the real lark-cli and adds the shim steps. It refuses, before
// anything is written, to replace a file at the shim location that install
// did not create — in particular the real lark-cli itself.
func planShim(p *plan, o Options, h Host) error {
	shim := filepath.Join(o.ShimDir, ShimName)
	real := o.RealCLI
	if real == "" {
		real = findReal(h.PATH, shim)
	}
	if err := checkSlot(shim, real); err != nil {
		return err
	}
	if real == "" {
		return errors.New("no lark-cli found on PATH apart from the shim location; pass --real-cli <path of the real lark-cli>")
	}
	if err := checkReal(real); err != nil {
		return err
	}
	info, _ := json.MarshalIndent(ShimInfo{Target: real, Config: o.Settings}, "", "  ")
	infoPath := ShimInfoPath(o.binary())
	p.add("record the real lark-cli in "+infoPath, func() error {
		return os.WriteFile(infoPath, append(info, '\n'), 0o600)
	})
	p.add(fmt.Sprintf("link the shim %s -> %s (real lark-cli: %s)", shim, o.binary(), real), func() error {
		return linkShim(shim, real, o.binary())
	})
	if first := firstOnPath(h.PATH); first != shim {
		p.note("WARNING: %s is not first in PATH; shells still run %s directly", o.ShimDir, first)
	}
	p.note("optional: set \"im\": {\"cli\": %q} in the settings so the daemon skips the shim", real)
	return nil
}

// checkSlot allows the shim location to be empty or to hold an earlier shim.
func checkSlot(shim, real string) error {
	if !exists(shim) || IsShim(shim) {
		return nil
	}
	if real == "" || sameFile(real, shim) {
		return fmt.Errorf("the real lark-cli is %s, exactly where the shim would go, and installing would overwrite it. "+
			"Move the real binary out of %s (for example to ~/.local/lib/lark-cli/), then run install again with "+
			"--shim --real-cli <its new path>; or use --shim-dir with a directory that comes earlier in PATH", shim, filepath.Dir(shim))
	}
	return fmt.Errorf("%s exists and was not written by sage-chatops; refusing to overwrite it. "+
		"Remove it yourself or choose another --shim-dir", shim)
}

func checkReal(real string) error {
	fi, err := os.Stat(real)
	if err != nil {
		return fmt.Errorf("real lark-cli: %w", err)
	}
	if fi.IsDir() || fi.Mode()&0o111 == 0 {
		return fmt.Errorf("real lark-cli %s is not an executable file", real)
	}
	if resolved, err := filepath.EvalSymlinks(real); err == nil && filepath.Base(resolved) == BinaryName {
		return fmt.Errorf("%s is a sage-chatops shim, not the real lark-cli", real)
	}
	return nil
}

// findReal returns the first executable lark-cli on PATH that is neither the
// shim location (by path or by identity) nor a shim.
func findReal(path, shim string) string {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, ShimName)
		if filepath.Clean(p) == filepath.Clean(shim) || sameFile(p, shim) || IsShim(p) {
			continue
		}
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

func firstOnPath(path string) string {
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, ShimName)
		if dir != "" && exists(p) {
			return p
		}
	}
	return "(none)"
}

// linkShim re-checks the location (it may have changed since planning) and
// replaces it atomically with a link to binary.
func linkShim(shim, real, binary string) error {
	if err := checkSlot(shim, real); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(shim), 0o755); err != nil {
		return err
	}
	tmp := shim + ".sage-chatops-new"
	_ = os.Remove(tmp)
	if err := os.Symlink(binary, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, shim)
}
