package boot

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var (
	noats   = param{key: "pci", val: "noats", list: true}
	realloc = param{key: "pci", val: "realloc", list: true}
	pt      = param{key: "iommu", val: "pt", list: true, against: []string{"off", "nopt"}}
	acs     = param{key: "pcie_acs_override", val: "downstream,multifunction", list: true}
	xeVFs   = param{key: "xe.max_vfs", val: "0"}
)

func on(p param) edit  { return edit{p, true} }
func out(p param) edit { return edit{p, false} }

func TestCommandLine(t *testing.T) {
	for _, c := range []struct {
		name, line string
		edits      []edit
		want       string
	}{
		{"empty", "", []edit{on(noats)}, "pci=noats"},
		{"added at the end", "quiet splash", []edit{on(noats)}, "quiet splash pci=noats"},
		{"trailing spaces stay", "quiet  ", []edit{on(noats)}, "quiet pci=noats  "},
		{"odd spacing stays", "  quiet   splash\tfoo ", []edit{on(noats)}, "  quiet   splash\tfoo pci=noats "},
		{"already there", "pci=noats quiet", []edit{on(noats)}, "pci=noats quiet"},
		{"already there in a list", "pci=realloc,noats", []edit{on(noats)}, "pci=realloc,noats"},
		{"joins the list", "quiet pci=realloc ro", []edit{on(noats)}, "quiet pci=realloc,noats ro"},
		{"joins the first of two", "pci=nomsi quiet pci=realloc", []edit{on(noats)}, "pci=nomsi,noats quiet pci=realloc"},
		{"two of the same key", "", []edit{on(noats), on(realloc)}, "pci=noats,realloc"},
		{"leaves the list", "pci=realloc,noats quiet", []edit{out(noats)}, "pci=realloc quiet"},
		{"leaves the start of the list", "pci=noats,realloc", []edit{out(noats)}, "pci=realloc"},
		{"alone in the list", "a pci=noats b", []edit{out(noats)}, "a b"},
		{"first", "pci=noats b", []edit{out(noats)}, "b"},
		{"last", "a pci=noats", []edit{out(noats)}, "a"},
		{"only", "pci=noats", []edit{out(noats)}, ""},
		{"repeated", "pci=noats a pci=noats,realloc", []edit{out(noats)}, "a pci=realloc"},
		{"absent", "a b", []edit{out(noats)}, "a b"},
		{"not a prefix", "pci=noatsx mypci=noats", []edit{out(noats)}, "pci=noatsx mypci=noats"},
		{"against", "iommu=off quiet", []edit{on(pt)}, "iommu=pt quiet"},
		{"against in a list", "iommu=nopt,strict", []edit{on(pt)}, "iommu=strict,pt"},
		{"another key alike", "intel_iommu=on", []edit{on(pt)}, "intel_iommu=on iommu=pt"},
		{"intel keeps its other values", "intel_iommu=sm_on", []edit{on(param{key: "intel_iommu", val: "on", list: true, against: []string{"off"}})}, "intel_iommu=sm_on,on"},
		{"single value replaced", "xe.max_vfs=7", []edit{on(xeVFs)}, "xe.max_vfs=0"},
		{"dash and underscore", "xe.max-vfs=0 a", []edit{out(xeVFs)}, "a"},
		{"value that starts alike", "xe.max_vfs=07", []edit{out(xeVFs)}, "xe.max_vfs=07"},
		{"several values", "a", []edit{on(acs)}, "a pcie_acs_override=downstream,multifunction"},
		{"several values, one there", "pcie_acs_override=downstream", []edit{on(acs)}, "pcie_acs_override=downstream,multifunction"},
		{"flag", "ro nomodeset quiet", []edit{out(param{key: "nomodeset"})}, "ro quiet"},
		{"init's own arguments", "ro quiet -- single", []edit{on(noats)}, "ro quiet pci=noats -- single"},
		{"quoted spaces", `dyndbg="file xe* +p" quiet`, []edit{on(noats)}, `dyndbg="file xe* +p" quiet pci=noats`},
		{"looks alike inside quotes", `dyndbg="a pci=noats b"`, []edit{out(noats)}, `dyndbg="a pci=noats b"`},
		{"quoted value", `pci="noats" a`, []edit{out(noats)}, "a"},
		{"quoted value joined", `pci="realloc"`, []edit{on(noats)}, "pci=realloc,noats"},
		{"variable", "$EXTRA quiet", []edit{on(noats)}, "$EXTRA quiet pci=noats"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := apply(c.line, c.edits)
			if err != nil || got != c.want {
				t.Errorf("%q, %v; want %q", got, err, c.want)
			}
			if again, _ := apply(got, c.edits); again != got {
				t.Errorf("doing it twice gives %q", again)
			}
		})
	}
	if _, err := apply(`quiet foo="a b`, []edit{on(noats)}); err == nil {
		t.Error("a line with an unclosed quote was edited")
	}
}

// sh evaluates a file as GRUB does and returns the kernel parameters it leads to.
func sh(t *testing.T, files []source) string {
	t.Helper()
	dir := t.TempDir()
	run := ""
	for _, f := range files {
		p := filepath.Join(dir, filepath.Base(f.path))
		if err := os.WriteFile(p, []byte(f.text), 0o600); err != nil {
			t.Fatal(err)
		}
		run += ". '" + p + "'\n"
	}
	b, err := exec.Command("sh", "-c", run+`printf '%s' "$GRUB_CMDLINE_LINUX $GRUB_CMDLINE_LINUX_DEFAULT"`).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

func TestGrubDefaults(t *testing.T) {
	head := "# comment with GRUB_CMDLINE_LINUX_DEFAULT=\"no\" and a stray \" quote\nGRUB_DISTRIBUTOR=`( . /etc/os-release; echo ${NAME:-Debian} ) 2>/dev/null || echo Debian`\nGRUB_TIMEOUT=5\n"
	for _, c := range []struct {
		name  string
		files []string // /etc/default/grub, then the fragments
		edits []edit
		text  []string // what the files must become
		line  string   // and what a shell makes of them
	}{
		{"usual", []string{head + "GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\nGRUB_CMDLINE_LINUX=\"\"\n"}, []edit{on(noats)},
			[]string{head + "GRUB_CMDLINE_LINUX_DEFAULT=\"quiet pci=noats\"\nGRUB_CMDLINE_LINUX=\"\"\n"}, "quiet pci=noats"},
		{"empty value", []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"\"\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"pci=noats\"\n"}, "pci=noats"},
		{"no value", []string{"GRUB_CMDLINE_LINUX_DEFAULT=\nGRUB_TIMEOUT=1\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=pci=noats\nGRUB_TIMEOUT=1\n"}, "pci=noats"},
		{"single quotes", []string{"GRUB_CMDLINE_LINUX_DEFAULT='quiet splash'\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT='quiet splash pci=noats'\n"}, "quiet splash pci=noats"},
		{"no quotes", []string{"GRUB_CMDLINE_LINUX_DEFAULT=quiet\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet pci=noats\"\n"}, "quiet pci=noats"},
		{"comment after it", []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\" # mine\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet pci=noats\" # mine\n"}, "quiet pci=noats"},
		{"missing", []string{"GRUB_TIMEOUT=1"}, []edit{on(noats)}, []string{"GRUB_TIMEOUT=1\nGRUB_CMDLINE_LINUX_DEFAULT=\"pci=noats\"\n"}, "pci=noats"},
		{"empty file", []string{""}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"pci=noats\"\n"}, "pci=noats"},
		{"commented out", []string{"#GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\n"}, []edit{on(noats)}, []string{"#GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\nGRUB_CMDLINE_LINUX_DEFAULT=\"pci=noats\"\n"}, "pci=noats"},
		{"twice: the last one counts", []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"a\"\nGRUB_CMDLINE_LINUX_DEFAULT=\"b\"\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"a\"\nGRUB_CMDLINE_LINUX_DEFAULT=\"b pci=noats\"\n"}, "b pci=noats"},
		{"joins the other variable", []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\nGRUB_CMDLINE_LINUX=\"pci=realloc\"\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\nGRUB_CMDLINE_LINUX=\"pci=realloc,noats\"\n"}, "pci=realloc,noats quiet"},
		{"two lines", []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet \\\n  splash\"\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet \\\n  splash pci=noats\"\n"}, "quiet splash pci=noats"},
		{"exported and indented", []string{"  export GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\n"}, []edit{on(noats)}, []string{"  export GRUB_CMDLINE_LINUX_DEFAULT=\"quiet pci=noats\"\n"}, "quiet pci=noats"},
		{"removed from both", []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet pci=noats\"\nGRUB_CMDLINE_LINUX=\"pci=noats,realloc\"\n"}, []edit{out(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\nGRUB_CMDLINE_LINUX=\"pci=realloc\"\n"}, "pci=realloc quiet"},
		{"a fragment replaces it", []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\n", "GRUB_CMDLINE_LINUX_DEFAULT=\"console=ttyS0\"\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\n", "GRUB_CMDLINE_LINUX_DEFAULT=\"console=ttyS0 pci=noats\"\n"}, "console=ttyS0 pci=noats"},
		{"a fragment adds to it", []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\n", "GRUB_CMDLINE_LINUX_DEFAULT=\"$GRUB_CMDLINE_LINUX_DEFAULT console=ttyS0\"\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"quiet pci=noats\"\n", "GRUB_CMDLINE_LINUX_DEFAULT=\"$GRUB_CMDLINE_LINUX_DEFAULT console=ttyS0\"\n"}, "quiet pci=noats console=ttyS0"},
		{"longer name", []string{"GRUB_CMDLINE_LINUX_DEFAULT_XEN=\"x\"\nGRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT_XEN=\"x\"\nGRUB_CMDLINE_LINUX_DEFAULT=\"quiet pci=noats\"\n"}, "quiet pci=noats"},
		{"escaped quotes", []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"dyndbg=\\\"file xe +p\\\" quiet\"\n"}, []edit{on(noats)}, []string{"GRUB_CMDLINE_LINUX_DEFAULT=\"dyndbg=\\\"file xe +p\\\" quiet pci=noats\"\n"}, "dyndbg=\"file xe +p\" quiet pci=noats"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var files []source
			for i, f := range c.files {
				files = append(files, source{"/etc/default/" + string(rune('a'+i)), f})
			}
			got, err := editGrub(files, c.edits)
			if err != nil {
				t.Fatal(err)
			}
			for i, f := range got {
				if f.text != c.text[i] {
					t.Errorf("file %d:\n%s\nwant:\n%s", i, f.text, c.text[i])
				}
			}
			if l := sh(t, got); l != c.line {
				t.Errorf("the shell reads %q, want %q", l, c.line)
			}
			again, _ := editGrub(got, c.edits)
			for i := range again {
				if again[i] != got[i] {
					t.Errorf("doing it twice gives %q", again[i].text)
				}
			}
		})
	}
	for name, text := range map[string]string{
		"unclosed":        "GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\nGRUB_TIMEOUT=5\n",
		"unclosed before": "GRUB_DISTRIBUTOR='Debian\nGRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\n",
		"glued pieces":    "GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"' splash'\n",
		"command":         "GRUB_CMDLINE_LINUX_DEFAULT=`cat /etc/cmdline`\n",
	} {
		if got, err := editGrub([]source{{"/etc/default/grub", text}}, []edit{on(noats)}); err == nil {
			t.Errorf("%s: edited to %q instead of being left alone", name, got[0].text)
		}
	}
}

func TestMenus(t *testing.T) {
	entry := "title Arch\r\nlinux /vmlinuz\r\noptions\troot=UUID=1 rw\r\n"
	if got, err := editLines(entry, []edit{on(noats)}, entryLine); err != nil || got != "title Arch\r\nlinux /vmlinuz\r\noptions\troot=UUID=1 rw pci=noats\r\n" {
		t.Errorf("%q %v", got, err)
	}
	usb := "label Unraid OS\n  append initrd=/bzroot\nlabel Safe\n  append initrd=/bzroot unraidsafemode\nlabel Memtest\n  kernel /memtest"
	want := "label Unraid OS\n  append initrd=/bzroot pci=noats\nlabel Safe\n  append initrd=/bzroot unraidsafemode\nlabel Memtest\n  kernel /memtest"
	if got, err := editLines(usb, []edit{on(noats)}, syslinuxLine); err != nil || got != want {
		t.Errorf("%q %v", got, err)
	}
	if got, err := editPlain("# root on ZFS\nroot=ZFS=rpool/ROOT/pve-1 boot=zfs", []edit{on(noats)}); err != nil || got != "# root on ZFS\nroot=ZFS=rpool/ROOT/pve-1 boot=zfs pci=noats" {
		t.Errorf("%q %v", got, err)
	}
	if got, err := editPlain("root=/dev/sda1\npci=noats\nquiet\n", []edit{out(noats)}); err != nil || plainLine(got) != "root=/dev/sda1 quiet" {
		t.Errorf("%q %v", got, err)
	}
	if got := grubby("ro pci=realloc", "ro pci=realloc,noats", []edit{on(noats)}).String(); got != "grubby --update-kernel=ALL --args=pci=realloc,noats" {
		t.Error(got)
	}
	if got := grubby("ro pci=noats quiet", "ro quiet", []edit{out(noats)}).String(); got != "grubby --update-kernel=ALL --remove-args=pci=noats" {
		t.Error(got)
	}
}
