package merakcode_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/TongTong313/merakcode"

// Dependencies are exact module-relative package paths. A trailing slash permits a subtree.
var allowedInternalDeps = map[string][]string{
	"internal/engine/messages":   {},
	"internal/engine/tools":      {},
	"internal/engine/workspaces": {},
	"internal/engine/tools/builtin": {
		"internal/engine/tools",
		"internal/engine/workspaces",
	},
	"internal/engine/events": {
		"internal/engine/messages",
	},
	"internal/engine/contexts/memories": {
		"internal/engine/messages",
	},
	"internal/engine/providers": {
		"internal/engine/messages",
	},
	"internal/engine/providers/openai": {
		"internal/engine/messages",
		"internal/engine/providers",
	},
	"internal/engine/providers/openaicompatible": {
		"internal/engine/messages",
		"internal/engine/providers",
	},
	"internal/engine/providers/deepseek": {
		"internal/engine/messages",
		"internal/engine/providers",
	},
	"internal/engine/providers/siliconflow": {
		"internal/engine/messages",
		"internal/engine/providers",
	},
	"internal/engine/providers/bailian": {
		"internal/engine/messages",
		"internal/engine/providers",
	},
	"internal/engine/providers/catalog": {
		"internal/engine/providers",
		"internal/engine/providers/openai",
		"internal/engine/providers/bailian",
		"internal/engine/providers/siliconflow",
		"internal/engine/providers/deepseek",
		"internal/engine/providers/openaicompatible",
	},
	"internal/engine/contexts": {
		"internal/engine/messages",
		"internal/engine/providers",
	},
	"internal/engine/sessions": {
		"internal/engine/messages",
		"internal/engine/contexts/memories",
	},
	"internal/engine/tasks": {
		"internal/engine/messages",
		"internal/engine/sessions",
	},
	"internal/engine/agents": {
		"internal/engine/messages",
		"internal/engine/events",
		"internal/engine/providers",
		"internal/engine/tools",
		"internal/engine/contexts",
		"internal/engine/sessions",
		"internal/engine/tasks",
	},
	"sdk": {
		"internal/engine/",
	},
	"runtime": {
		"sdk",
	},
	// Phase 10 uses this command to exercise the engine. Switch it to sdk in Phase 11.
	"cmd/merak-dev": {
		"internal/engine/",
	},
}

// Only registered adapters may depend on their vendor's Go SDK.
var vendorAllowedPackages = map[string][]string{
	"github.com/openai/openai-go": {
		"internal/engine/providers/openai",
		"internal/engine/providers/openaicompatible",
		"internal/engine/providers/deepseek",
		"internal/engine/providers/siliconflow",
		"internal/engine/providers/bailian",
	},
}

func validateImports(root string) error {
	return fs.WalkDir(os.DirFS(root), ".", func(filename string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if filename == "docs" || entry.Name() == ".git" || entry.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go") {
			return nil
		}
		pkg := path.Dir(filename)
		allowed, registered := allowedInternalDeps[pkg]
		if !registered && isManagedPackage(pkg) {
			return fmt.Errorf("architecture violation: unregistered package %s (%s)", pkg, filename)
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, filename), nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			dependency, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return fmt.Errorf("%s: invalid import %s: %w", filename, imp.Path.Value, err)
			}
			if err := checkDependency(pkg, dependency, allowed, registered); err != nil {
				return fmt.Errorf("%s: %w", filename, err)
			}
		}
		return nil
	})
}

func checkDependency(pkg, dependency string, allowed []string, registered bool) error {
	for vendor, adapters := range vendorAllowedPackages {
		if inPackageTree(dependency, vendor) && !slices.Contains(adapters, pkg) {
			return fmt.Errorf("vendor leak: %s must not import %s", pkg, dependency)
		}
	}
	if !inPackageTree(dependency, modulePath) {
		return nil
	}
	target := strings.TrimPrefix(dependency, modulePath+"/")
	if !registered && isEnginePackage(target) {
		return fmt.Errorf("architecture violation: use sdk to access %s", dependency)
	}
	if registered && !isAllowed(target, allowed) {
		return fmt.Errorf("architecture violation: %s must not import %s", pkg, dependency)
	}
	return nil
}

func isManagedPackage(pkg string) bool {
	return isEnginePackage(pkg) || inPackageTree(pkg, "sdk") || inPackageTree(pkg, "runtime")
}

func isEnginePackage(pkg string) bool {
	return inPackageTree(pkg, "internal/engine")
}

func inPackageTree(pkg, root string) bool {
	return pkg == root || strings.HasPrefix(pkg, root+"/")
}

func isAllowed(target string, allowed []string) bool {
	for _, rule := range allowed {
		if target == rule || (strings.HasSuffix(rule, "/") && strings.HasPrefix(target, rule)) {
			return true
		}
	}
	return false
}

func TestArchitectureBoundaries(t *testing.T) {
	if err := validateImports("."); err != nil {
		t.Fatal(err)
	}
}

func TestInternalDependencies(t *testing.T) {
	for _, tc := range []struct {
		pkg        string
		dependency string
		wantError  string
	}{
		{
			pkg:        "internal/engine/messages",
			dependency: "internal/engine/agents",
			wantError:  "architecture violation",
		},
		{
			pkg:        "internal/engine/events",
			dependency: "internal/engine/messages",
			wantError:  "",
		},
		{
			pkg:        "runtime",
			dependency: "internal/engine/messages",
			wantError:  "architecture violation",
		},
		{
			pkg:        "runtime",
			dependency: "sdk",
			wantError:  "",
		},
		{
			pkg:        "sdk",
			dependency: "internal/engine/agents",
			wantError:  "",
		},
	} {
		t.Run(tc.pkg+"_imports_"+tc.dependency, func(t *testing.T) {
			checkImport(t, tc.pkg, modulePath+"/"+tc.dependency, tc.wantError)
		})
	}
}

func TestPackageRegistration(t *testing.T) {
	for _, pkg := range []string{
		"internal/engine/unknown",
		"sdk/unknown",
		"runtime/unknown",
	} {
		t.Run(pkg, func(t *testing.T) {
			checkImport(t, pkg, "fmt", "unregistered package")
		})
	}
	t.Run("product uses SDK", func(t *testing.T) {
		checkImport(t, "cmd/merak", modulePath+"/internal/engine/messages", "use sdk")
		checkImport(t, "cmd/merak", modulePath+"/sdk", "")
	})
	t.Run("only the dev command has a temporary exception", func(t *testing.T) {
		checkImport(t, "cmd/merak-dev", modulePath+"/internal/engine/messages", "")
		checkImport(t, "cmd/merak-dev/child", modulePath+"/internal/engine/messages", "use sdk")
	})
}

func TestPeerAdapterIsolation(t *testing.T) {
	const base = "internal/engine/providers/"
	peers := []string{
		"openai",
		"bailian",
		"siliconflow",
		"deepseek",
		"openaicompatible",
	}
	for _, peer := range peers {
		checkImport(t, base+peer, "github.com/openai/openai-go/v3/option", "")
		for _, other := range peers {
			if other != peer {
				checkImport(t, base+peer, modulePath+"/"+base+other, "architecture violation")
			}
		}
	}
}

func TestVendorSDKIsolation(t *testing.T) {
	const vendor = "github.com/openai/openai-go"
	checkImport(t, "internal/engine/providers/catalog", vendor+"/v3", "vendor leak")
	checkImport(t, "internal/engine/agents", vendor+"/v3", "vendor leak")
	checkImport(t, "internal/engine/providers/openai", vendor+"/v3/option", "")
	checkImport(t, "cmd/example", vendor, "vendor leak")
	checkImport(t, "internal/engine/agents", vendor+"-example", "")
}

func checkImport(t *testing.T, pkg, dependency, wantError string) {
	t.Helper()
	root := t.TempDir()
	writeTestGoFile(t, root, pkg+"/example.go", "package example\nimport _ "+strconv.Quote(dependency)+"\n")
	err := validateImports(root)
	if wantError == "" {
		if err != nil {
			t.Fatal(err)
		}
	} else if err == nil || !strings.Contains(err.Error(), wantError) {
		t.Fatalf("%s imports %s: want %q, got %v", pkg, dependency, wantError, err)
	}
}

func writeTestGoFile(t *testing.T, root, relPath, src string) {
	t.Helper()
	filename := filepath.Join(root, relPath)
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}
