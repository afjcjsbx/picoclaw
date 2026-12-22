package evolution

import (
	"path/filepath"
	"testing"
)

func TestSkillDirsUseHostEnvironment(t *testing.T) {
	builtin := t.TempDir()
	home := t.TempDir()
	t.Setenv(envBuiltinSkills, builtin)
	t.Setenv(envPicoclawHome, home)

	if got := builtinSkillsDir(); got != builtin {
		t.Fatalf("builtinSkillsDir() = %q, want %q", got, builtin)
	}
	if got := globalSkillsDir("/tmp/any-workspace"); got != filepath.Join(home, "skills") {
		t.Fatalf("globalSkillsDir() = %q, want %q", got, filepath.Join(home, "skills"))
	}
}
