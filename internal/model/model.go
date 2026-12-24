// Package model holds the types shared by the backend packages and the web UI.
// web/src/lib/types.ts mirrors this file: change both together.
package model

import (
	"cmp"
	"slices"
	"time"

	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/plan"
)

// State is everything the UI needs to draw itself, telemetry aside. It is read
// again after every "state" event.
type State struct {
	Version string    `json:"version"`
	Host    HostInfo  `json:"host"`
	GPUs    []*GPU    `json:"gpus"`
	Boot    BootState `json:"boot"`
	// Busy is true while a job is changing the machine.
	Busy bool `json:"busy"`
}

// Platform names the kind of host, which decides how settings persist.
type Platform string

// Platforms.
const (
	Proxmox Platform = "proxmox"
	TrueNAS Platform = "truenas"
	Unraid  Platform = "unraid"
	Debian  Platform = "debian" // Debian, Ubuntu and derivatives
	Fedora  Platform = "fedora" // Fedora, RHEL and derivatives
	SUSE    Platform = "suse"   // openSUSE and SUSE Linux Enterprise
	Arch    Platform = "arch"
	OtherOS Platform = "other"
)

// HostInfo describes the managed machine.
type HostInfo struct {
	Hostname  string   `json:"hostname"`
	Kernel    string   `json:"kernel"`
	Platform  Platform `json:"platform"`
	OSName    string   `json:"osName"`    // PRETTY_NAME
	CPUVendor string   `json:"cpuVendor"` // "intel", "amd", ""
	Container bool     `json:"container"`
	ReadOnly  bool     `json:"readOnly"`
	Simulated bool     `json:"simulated"`
	// Problem is a deployment mistake that prevents working ("pid-host", ...).
	Problem string `json:"problem,omitempty"`
	IOMMU   bool   `json:"iommu"`
	// Lockdown is "none", "integrity" or "confidentiality".
	Lockdown string `json:"lockdown"`
	Cmdline  string `json:"cmdline"`
	// Virtual is true when the "host" is itself a virtual machine or an LXC.
	Virtual string `json:"virtual,omitempty"`
}

// GPU is a Battlemage card as the PCI bus and its driver show it.
type GPU struct {
	BDF       string `json:"bdf"`
	Model     string `json:"model"` // "Arc Pro B50"
	Maker     string `json:"maker"` // "Intel", "ASRock", "" (one not known here)
	Board     string `json:"board"` // the maker and what tells its boards apart: "ASRock Creator"
	Chip      string `json:"chip"`  // "G21", "G31"
	Vendor    string `json:"vendor"`
	Device    string `json:"device"`
	SubVendor string `json:"subVendor"`
	SubDevice string `json:"subDevice"`

	VRAMBytes int64 `json:"vramBytes"` // nominal
	TDPWatts  int   `json:"tdpWatts"`

	Driver string `json:"driver"` // "xe", "vfio-pci", "xe-vfio-pci", "" (none)
	// Override is driver_override ("" when unset).
	Override     string `json:"override"`
	BootVGA      bool   `json:"bootVga"`
	Runtime      string `json:"runtime"` // power/runtime_status
	PowerControl string `json:"powerControl"`

	IOMMUGroup string   `json:"iommuGroup"`
	GroupPeers []string `json:"groupPeers"` // other non-bridge devices in the group

	Link LinkInfo `json:"link"`
	// PFBar is the size of the VRAM window of the card itself; VFWindow the
	// address space reserved at boot for the VRAM windows of all its VFs.
	PFBar    int64  `json:"pfBar"`
	VFWindow int64  `json:"vfWindow"`
	ReBAR    bool   `json:"rebar"`
	ATS      string `json:"ats"`  // "on", "off", "" (unknown)
	ASPM     string `json:"aspm"` // of the slot link: "L1", "L0s L1", "off", ""

	Audio    string `json:"audio"`    // BDF of the card's audio device
	Upstream string `json:"upstream"` // BDF of the card's switch (real slot link)
	Card     string `json:"card"`     // "/dev/dri/card1"
	Render   string `json:"render"`   // "/dev/dri/renderD128"
	// RenderPath is another name for it that does not change from one boot to the next:
	// "/dev/dri/by-path/pci-0000:03:00.0-render". Empty where nobody makes it.
	RenderPath string `json:"renderPath,omitempty"`
	MEI        string `json:"mei"` // "/dev/mei0"

	// TotalVFs is what the driver offers; HWTotalVFs what the card's firmware
	// declares in its configuration space.
	TotalVFs   int `json:"totalVfs"`
	HWTotalVFs int `json:"hwTotalVfs"`
	NumVFs     int `json:"numVfs"`
	// NextVFs is how many there will be after the restart when Cefiro has written an
	// FWDATA with more than there are now; otherwise 0.
	NextVFs int `json:"nextVfs,omitempty"`

	Survivability string `json:"survivability,omitempty"` // "Boot", "Runtime"

	SRIOV SRIOVState `json:"sriov"`
	VFs   []*VF      `json:"vfs"`
	Users []User     `json:"users"` // who holds the card itself
	Sound []User     `json:"-"`     // who holds its audio device
}

// Room is how many VFs fit at the next boot, as far as is known.
func (g *GPU) Room() int { return max(g.TotalVFs, g.NextVFs) }

// Cured reports that the saved split does not fit now and will be created by the restart
// that brings in the FWDATA Cefiro has written. iommu: the host has it on, and without it
// no split for a VM is created, whatever fits.
func (g *GPU) Cured(iommu bool) bool {
	d := g.SRIOV.Desired
	return d != nil && len(d.VFs) > g.HWTotalVFs && len(d.VFs) <= g.NextVFs && (iommu || !d.ForVMs())
}

// Owners are the VMs that have the card itself assigned, and mute those of them that do
// not have its audio device.
func (g *GPU) Owners() (all, mute []User) {
	for _, u := range g.Users {
		if u.Kind != "vm" {
			continue
		}
		all = append(all, u)
		if g.Audio != "" && !slices.ContainsFunc(g.Sound, func(s User) bool { return s.Kind == u.Kind && s.ID == u.ID }) {
			mute = append(mute, u)
		}
	}
	return
}

// LinkInfo is the PCIe link of the slot, read at the card's upstream port: the
// GPU function always claims 2.5 GT/s x1.
type LinkInfo struct {
	Speed    string `json:"speed"` // "32.0 GT/s"
	Width    int    `json:"width"`
	MaxSpeed string `json:"maxSpeed"`
	MaxWidth int    `json:"maxWidth"`
}

// VF is an enabled virtual function.
type VF struct {
	N          int    `json:"n"` // from 1, as xe numbers them
	BDF        string `json:"bdf"`
	Driver     string `json:"driver"`
	Override   string `json:"override"`
	IOMMUGroup string `json:"iommuGroup"`
	Bar        int64  `json:"bar"`
	Render     string `json:"render"`
	// VRAM is -1 when this kernel does not let us read it.
	VRAM      int64  `json:"vram"`
	QuantumMS int    `json:"quantumMs"`
	TimeoutUS int    `json:"timeoutUs"`
	Label     string `json:"label"`
	Users     []User `json:"users"`
}

// User is something that holds a device, or is configured to.
type User struct {
	Kind string `json:"kind"` // "vm", "container", "process"
	ID   string `json:"id"`   // what the hypervisor calls it, container id or PID
	Name string `json:"name"` // what its owner calls it, which is what people are shown
	PID  int    `json:"pid,omitempty"`
	// Running means it has the device open now. Otherwise it is only configured.
	Running bool   `json:"running"`
	Via     string `json:"via"` // "vfio", "dri", "mei", "config"
}

// Names lists users in the middle of a sentence, each once: "la VM win11 y el
// contenedor jellyfin". The number some hypervisors give is only for those that
// have no name.
func Names(us []User) i18n.Text {
	var es, en []string
	for _, u := range us {
		n := cmp.Or(u.Name, u.ID)
		t := i18n.T("el proceso "+n, "process "+n)
		switch u.Kind {
		case "vm":
			t = i18n.T("la VM "+n, "VM "+n)
		case "container":
			t = i18n.T("el contenedor "+n, "container "+n)
		default:
			if u.PID > 0 {
				t = i18n.F("el proceso %[1]s (PID %[2]d)", "process %[1]s (PID %[2]d)", n, u.PID)
			}
		}
		if !slices.Contains(en, t.EN) {
			es, en = append(es, t.ES), append(en, t.EN)
		}
	}
	return i18n.T(i18n.And(es, " y "), i18n.And(en, " and "))
}

// SRIOVState is what can be done with SR-IOV on a card, and how.
type SRIOVState struct {
	Supported bool      `json:"supported"`
	Reason    i18n.Text `json:"reason"`
	// Method: "sysfs" (7.1+), "mixed" (6.19-7.0), "debugfs" (6.17-6.18), "".
	Method   string `json:"method"`
	CanVRAM  bool   `json:"canVram"`
	CanSched bool   `json:"canSched"`

	// UsableVRAM is the VRAM the driver can hand out; Estimated tells that it is
	// derived from the model instead of read from the driver.
	UsableVRAM int64 `json:"usableVram"`
	Estimated  bool  `json:"estimated"`
	// BarFor[n-1] is the window each VF gets with n VFs.
	BarFor []int64 `json:"barFor"`

	PFQuantumMS int `json:"pfQuantumMs"`
	PFTimeoutUS int `json:"pfTimeoutUs"`
	// TurnsDiffer: the graphics and media units have different turns, which only
	// a script does. The values given are then those of the graphics unit, or the
	// app's defaults when not even that can be read.
	TurnsDiffer bool `json:"turnsDiffer"`

	Desired *SRIOVConfig `json:"desired"` // saved configuration
	// Staged: it was chosen for the next boot, and the machine has not restarted since.
	Staged bool `json:"staged,omitempty"`
	// Unused: the same, also when another mode was chosen afterwards. It has never been
	// in force, so nothing can differ from it.
	Unused bool `json:"-"`
	// Other: there are VFs, and the saved split is another one, in number, memory or turns,
	// that is not just waiting for the restart. Which driver each has does not count: it
	// changes when a VM takes it or leaves it.
	Other bool `json:"other,omitempty"`
	// Broken: some of the VFs were made halfway and do not work. Applying makes them all again.
	Broken bool `json:"broken,omitempty"`
	// Drift lists how the live state differs from the saved configuration.
	Drift []i18n.Text `json:"drift"`
}

// SRIOVConfig is a full partitioning of a card.
type SRIOVConfig struct {
	VFs []VFConfig `json:"vfs"`
	// Host is the share of the physical function.
	HostQuantumMS int `json:"hostQuantumMs"`
	HostTimeoutUS int `json:"hostTimeoutUs"`
	// PaceMS is the turn that the person takes as the normal one, against which the page shows
	// the priorities. The card knows nothing about it. 0 when it is not known.
	PaceMS int `json:"paceMs,omitempty"`
	// Noted: Cefiro saved it on its own before removing VFs that a script had made, and
	// nobody has applied it since.
	Noted bool `json:"noted,omitempty"`
}

// ForVMs reports that some of the VFs are not for the host.
func (c *SRIOVConfig) ForVMs() bool {
	return slices.ContainsFunc(c.VFs, func(v VFConfig) bool { return v.Driver != "xe" })
}

// VFConfig is the desired state of one VF.
type VFConfig struct {
	VRAMMiB   int64  `json:"vramMib"`
	QuantumMS int    `json:"quantumMs"`
	TimeoutUS int    `json:"timeoutUs"`
	Driver    string `json:"driver"` // "vfio-pci", "xe", "none"
	Label     string `json:"label"`
}

// TuningState is what can be adjusted on a card.
type TuningState struct {
	Available bool      `json:"available"`
	Reason    i18n.Text `json:"reason"`

	ClockMin     Range        `json:"clockMin"` // MHz, render GT
	ClockMax     Range        `json:"clockMax"`
	PowerCap     Range        `json:"powerCap"`  // W
	TempLimit    Range        `json:"tempLimit"` // °C, needs an unofficial patch
	PowerProfile PowerProfile `json:"powerProfile"`
	Fan          FanState     `json:"fan"`
	Hold         Hold         `json:"hold"`

	Desired *TuningConfig `json:"desired"`
	Drift   []i18n.Text   `json:"drift"`
	Guide   *TuningGuide  `json:"guide,omitempty"`
}

// TuningGuide helps to choose: what may be wanted from a card, and what each control
// takes to work.
type TuningGuide struct {
	Goals []Goal `json:"goals"`
	// Needs by control: "hold", "power", "temp", "fan", "clock" and "profile"; or only
	// "card" when nothing can be adjusted.
	Needs map[string][]Need `json:"needs"`
}

// Goal is a set of values with a purpose.
type Goal struct {
	ID     string       `json:"id"` // "temp", "cool", "save", "full"
	Title  i18n.Text    `json:"title"`
	Text   i18n.Text    `json:"text"` // what it does and what it costs
	Config TuningConfig `json:"config"`
}

// Need is something that a control takes, and whether this machine has it.
type Need struct {
	ID     string     `json:"id"`
	Status NeedStatus `json:"status"`
	Title  i18n.Text  `json:"title"`
	Detail i18n.Text  `json:"detail"` // what there is, and how to get what is missing
	More   i18n.Text  `json:"more"`   // what can be missed without harm
	// Commands get it, run on the host by the person.
	Commands []string `json:"commands,omitempty"`
	Page     string   `json:"page,omitempty"` // where Cefiro solves it
	Link     string   `json:"link,omitempty"`
}

// NeedStatus tells whether something needed is there.
type NeedStatus string

// Need statuses. NeedWarn does not prevent anything, but it gets in the way.
const (
	NeedOK      NeedStatus = "ok"
	NeedMissing NeedStatus = "missing"
	NeedUnknown NeedStatus = "unknown"
	NeedWarn    NeedStatus = "warn"
)

// Range is an adjustable number.
type Range struct {
	Supported bool      `json:"supported"`
	Reason    i18n.Text `json:"reason"` // why not, or a caveat
	Value     float64   `json:"value"`
	Min       float64   `json:"min"`
	Max       float64   `json:"max"`
	Default   float64   `json:"default"`
	Step      float64   `json:"step"`
}

// Hold is the temperature that Cefiro itself keeps a card under while it runs, by
// lowering its power limit. PowerCap is always the limit without that.
type Hold struct {
	Supported bool      `json:"supported"`
	Reason    i18n.Text `json:"reason"`
	Value     int       `json:"value"`   // °C, 0 when it is off
	Failing   bool      `json:"failing"` // the card does not take the limits that this needs
	Min       int       `json:"min"`
	Max       int       `json:"max"`
	Advised   int       `json:"advised"` // to start from
}

// PowerProfile is the SLPC profile.
type PowerProfile struct {
	Supported bool      `json:"supported"`
	Reason    i18n.Text `json:"reason"`
	Value     string    `json:"value"` // "base", "power_saving"
	Options   []string  `json:"options"`
}

// FanPoint is a point of a fan curve.
type FanPoint struct {
	TempC   int `json:"tempC"`
	Percent int `json:"percent"`
}

// FanState describes fan control.
type FanState struct {
	Supported bool       `json:"supported"`
	Reason    i18n.Text  `json:"reason"`
	Mode      string     `json:"mode"` // "auto", "manual", "full"
	Points    []FanPoint `json:"points"`
	MaxRPM    int        `json:"maxRpm"`
	// Guard: firmware forces maximum fan near the thermal limit whatever the curve.
	GuardSupported bool `json:"guardSupported"`
	Guard          bool `json:"guard"`
}

// TuningConfig holds the values to apply. nil means "leave the default".
type TuningConfig struct {
	ClockMin     *int       `json:"clockMin,omitempty"`
	ClockMax     *int       `json:"clockMax,omitempty"`
	PowerCap     *int       `json:"powerCap,omitempty"`
	TempLimit    *int       `json:"tempLimit,omitempty"`
	PowerProfile string     `json:"powerProfile,omitempty"`
	FanMode      string     `json:"fanMode,omitempty"` // "auto", "manual", "full"
	FanCurve     []FanPoint `json:"fanCurve,omitempty"`
	// HoldTemp is for the app: the boot service cannot watch the card.
	HoldTemp *int `json:"holdTemp,omitempty"`
}

// Empty reports whether everything is left at its default.
func (c *TuningConfig) Empty() bool {
	return c == nil || c.HoldTemp == nil && !c.AtBoot()
}

// AtBoot reports whether there is something that the card forgets when it starts,
// and that somebody has to set again.
func (c *TuningConfig) AtBoot() bool {
	return c != nil && (c.ClockMin != nil || c.ClockMax != nil || c.PowerCap != nil || c.TempLimit != nil || c.PowerProfile != "" || c.FanMode != "" || len(c.FanCurve) > 0)
}

// Component is one of the four independently updatable parts of the firmware.
type Component string

// Components.
const (
	FWCode    Component = "fwcode"
	FWData    Component = "fwdata"
	OpromCode Component = "opromcode"
	OpromData Component = "opromdata"
)

// FirmwareState is what the card runs.
type FirmwareState struct {
	BDF       string    `json:"bdf"`
	Available bool      `json:"available"`
	Reason    i18n.Text `json:"reason"`
	// Writing: somebody is writing the card's firmware right now, Cefiro or not, or the
	// card has not come back yet from a write by somebody else. No event tells the end.
	Writing bool     `json:"writing"`
	IGSC    string   `json:"igsc"` // version of the tool
	Parts   []FWPart `json:"parts"`
	// DataArbSVN is the anti-rollback number of the FWDATA; MinArbSVN the minimum
	// FW code the card accepts.
	DataArbSVN int `json:"dataArbSvn"`
	MinArbSVN  int `json:"minArbSvn"`
	// NoReturn: somebody else wrote an FWDATA whose anti-rollback number is higher, so
	// the card no longer takes the one it had.
	NoReturn bool `json:"noReturn"`
	// ImageFirst: an FWDATA that waits for the restart may take VFs away, it cannot be
	// replaced before, and the library has none to get them back with.
	ImageFirst bool `json:"imageFirst"`
	// RestartFirst: no FWDATA can be written before a restart. Somebody else wrote the one
	// that waits for it, and there is no telling which one it is.
	RestartFirst bool `json:"-"`
	// Unread: the card has not said now which FWDATA it has. The rest is what was known.
	Unread bool `json:"-"`
	// Profile is the FWDATA the card carries, once identified.
	Profile *Profile `json:"profile"`
	// Protected: FWDATA changes are locked until the person unlocks them.
	Protected bool       `json:"protected"`
	Fwupd     FwupdState `json:"fwupd"`
	// Rare: the public updates would replace this FWDATA with one of fewer VFs.
	Rare bool `json:"rare"`
	// ColdBootPending lists components written that only start after a power cut;
	// RestartPending the ones for which an ordinary restart is enough.
	ColdBootPending []Component `json:"coldBootPending"`
	RestartPending  []Component `json:"restartPending"`
	// HasBackup: there is a copy of the memory of this very card.
	HasBackup  bool        `json:"hasBackup"`
	ReadAt     time.Time   `json:"readAt"`
	Candidates []Candidate `json:"candidates"`
	// Presets are ready-made choices of the four parts, and BoardNote what cannot be
	// had for this board.
	Presets   []FWPreset `json:"presets"`
	BoardNote i18n.Text  `json:"boardNote"`
	// Label is a note the maker left in the FWDATA, "" when there is none. It is free
	// text, to be shown and not to be acted on.
	Label string `json:"label"`
}

// FWPreset is a choice of the four parts of the firmware made for a purpose.
type FWPreset struct {
	// ID: "flexible" (the FWDATA with the most VFs), "newest", "stable". Two that come
	// to the same are one: the other goes in Also.
	ID   string   `json:"id"`
	Also []string `json:"also,omitempty"`
	// Recommended: one at most, and none if its FWDATA takes VFs away.
	Recommended bool           `json:"recommended"`
	Parts       []FWPresetPart `json:"parts"`
	// Changes are what the card gains and loses with the FWDATA, also while it is still to
	// be downloaded or locked. What another part takes away is in its Loss.
	Changes []plan.Change `json:"changes"`
	// Problem is a known fault of what the card would be left with.
	Problem i18n.Text `json:"problem"`
	// Sources is what has to be downloaded first.
	Sources []Source `json:"sources"`
}

// FWPresetPart is what a preset does with a part.
type FWPresetPart struct {
	Component Component `json:"component"`
	Now       string    `json:"now"` // "" when the card does not say
	Version   string    `json:"version"`
	VFs       int       `json:"vfs"` // FWDATA only
	Golden    bool      `json:"golden"`
	// Published is the day Intel first offered it.
	Published string `json:"published"`
	// Status: "change", "same", "keep" (the card has a newer one), "none" (nobody
	// publishes it for this board), "blocked" (it cannot be written now: see Why).
	Status string    `json:"status"`
	Why    i18n.Text `json:"why"`
	Fix    i18n.Text `json:"fix"`
	// Via is another FWDATA that has to be written first, because the card has one with the
	// number of this one and igsc does not take it. After a restart comes this one.
	Via *FWPresetPart `json:"via,omitempty"`
	// Loss is what writing this part takes away. Empty: nothing, or it is not written.
	Loss i18n.Text `json:"loss"`
	// SHA256 is the image to write. Empty when it has to be downloaded.
	SHA256 string `json:"sha256"`
}

// FWPart is the installed version of a component.
type FWPart struct {
	Component Component `json:"component"`
	Version   string    `json:"version"` // "21.1182", "203.37", "23.1066"
	Raw       string    `json:"raw"`     // as igsc prints it
}

// FwupdState says whether fwupd could overwrite the FWDATA behind our back.
type FwupdState struct {
	Installed bool   `json:"installed"`
	Version   string `json:"version"`
	Blocked   bool   `json:"blocked"`
}

// Profile is what an FWDATA image makes of the card.
type Profile struct {
	SHA256    string  `json:"sha256,omitempty"`
	Version   string  `json:"version"`
	VFs       int     `json:"vfs"`      // -1: unknown
	VFBarMiB  int64   `json:"vfBarMib"` // per VF, as reserved at boot
	TempMin   int     `json:"tempMin"`  // 0,0: the card exposes no limit
	TempMax   int     `json:"tempMax"`
	PowerMinW float64 `json:"powerMinW"`
	PowerMaxW float64 `json:"powerMaxW"`
	BuildDate string  `json:"buildDate"`
	// Golden marks the rare images with 24 VFs. It is not the "golden-*" folder of
	// Intel's packages, which merely holds the previous version.
	Golden bool `json:"golden"`
	// LimitsKnown is false when the image is not in the catalogue, or several fit
	// and disagree: the ranges above are then unknown, not absent.
	LimitsKnown bool `json:"limitsKnown"`
	// Exact is false when the profile was inferred from what the card reports and
	// more than one image fits.
	Exact bool `json:"exact"`
}

// Image is a firmware file kept in the library.
type Image struct {
	SHA256    string    `json:"sha256"`
	Component Component `json:"component"`
	Version   string    `json:"version"`
	Board     string    `json:"board"`
	// Devices: "8086:e212/8086:1114" for signed-per-board images; empty for the
	// ones shared by a whole chip.
	Devices []string `json:"devices"`
	Chip    string   `json:"chip"` // "G21", "G31", "" (any)
	Size    int64    `json:"size"`
	Build   string   `json:"build"`
	ArbSVN  int      `json:"arbSvn"`
	Known   bool     `json:"known"` // its SHA-256 is in the catalogue
	// Late: it came out after this version of Cefiro, and its publisher has been checked.
	Late    bool      `json:"late,omitempty"`
	Profile *Profile  `json:"profile,omitempty"`
	Sources []string  `json:"sources"` // "driver 9261 golden", "LVFS 21.1180 main"
	File    string    `json:"file"`    // original name
	AddedAt time.Time `json:"addedAt"`
}

// Candidate is a library image evaluated against a card.
type Candidate struct {
	Image *Image `json:"image"`
	// Verdict: "upgrade", "same", "older", "sidegrade" (FWDATA with another
	// profile), "incompatible".
	Verdict string `json:"verdict"`
	// Recommended marks what "update without losing anything" would install.
	Recommended bool `json:"recommended"`
	// Newest: the image is known, and no later one is for this part of the card, also
	// among those that can be downloaded.
	Newest  bool          `json:"newest"`
	Changes []plan.Change `json:"changes"` // gains and losses
	Notices []plan.Notice `json:"notices"`
}

// Source is somewhere firmware can be downloaded from.
type Source struct {
	ID    string    `json:"id"` // "lvfs-21.1180", "intel-8804"
	Name  string    `json:"name"`
	Bytes int64     `json:"bytes"`
	Date  string    `json:"date"`
	Notes i18n.Text `json:"notes"`
	// Golden: contains a 24 VF image.
	Golden bool `json:"golden"`
	Have   bool `json:"have"` // everything in it is already in the library
	// Late: it came out after this version of Cefiro. Odd is how many images it has that
	// this version does not understand.
	Late bool `json:"late,omitempty"`
	Odd  int  `json:"odd,omitempty"`
}

// Mode is what happens to a card at boot.
type Mode string

// Modes.
const (
	ModeXe    Mode = "xe"    // normal: the host uses the whole card
	ModeSRIOV Mode = "sriov" // the host keeps it and splits it into VFs
	ModeVFIO  Mode = "vfio"  // reserved whole for one VM
	ModeNone  Mode = "none"  // nobody touches it
)

// BootState is how the host starts, card by card.
type BootState struct {
	Supported  bool          `json:"supported"`
	Reason     i18n.Text     `json:"reason"`
	Bootloader string        `json:"bootloader"` // "grub", "systemd-boot", "truenas", "unraid", ""
	Initramfs  string        `json:"initramfs"`  // "initramfs-tools", "dracut", "mkinitcpio", ""
	Params     []KernelParam `json:"params"`
	Cards      []BootCard    `json:"cards"`
	Service    ServiceState  `json:"service"`
	// Stale are reservations of ours for a card that is no longer at that address.
	Stale []StaleEntry `json:"stale"`
}

// Waits reports whether a kernel option has been changed since the machine started.
func (b *BootState) Waits() bool {
	return slices.ContainsFunc(b.Params, func(p KernelParam) bool { return p.Active != p.Configured })
}

// StaleEntry is a boot reservation without its card.
type StaleEntry struct {
	BDF  string `json:"bdf"`
	IDs  string `json:"ids"`  // "8086:e212/8086:1114"
	Mode Mode   `json:"mode"` // what it would do: ModeVFIO or ModeNone
}

// KernelParam is a kernel option worth knowing about.
type KernelParam struct {
	Param string    `json:"param"` // "pci=noats"
	Title i18n.Text `json:"title"`
	Body  i18n.Text `json:"body"`
	// Active: in the running kernel. Configured: will be there at next boot.
	Active     bool `json:"active"`
	Configured bool `json:"configured"`
	// Advice: "recommended", "optional", "avoid", "useless".
	Advice string `json:"advice"`
}

// BootCard is the boot mode of a card.
type BootCard struct {
	BDF string `json:"bdf"`
	// Now is what is in force; Next what the next boot will do.
	Now  Mode `json:"now"`
	Next Mode `json:"next"`
	// Ours: it is Cefiro's boot service that splits it, not a script of the person.
	Ours      bool          `json:"ours,omitempty"`
	Conflicts []Conflict    `json:"conflicts"`
	Profiles  []BootProfile `json:"profiles"`
}

// BootProfile is a way for a card to start, with the options that go with it here.
type BootProfile struct {
	Mode Mode `json:"mode"`
	// Blocked: it cannot be chosen yet. Why says the reason, or what to know before
	// when it can; Fix the way out, and Page where Cefiro has it.
	Blocked bool      `json:"blocked,omitempty"`
	Why     i18n.Text `json:"why"`
	Fix     i18n.Text `json:"fix"`
	Page    string    `json:"page,omitempty"`
	// NeedsSplit: how to split the card has to be chosen too. That is not one of the
	// reasons above. With the card away from the host it has to wait for the restart.
	NeedsSplit bool            `json:"needsSplit,omitempty"`
	Options    []ProfileOption `json:"options"`
}

// ProfileOption is a kernel parameter that matters to a profile.
type ProfileOption struct {
	Param string    `json:"param"`
	Title i18n.Text `json:"title"`
	// On is what is proposed; Set tells that the next boot already has it.
	On  bool      `json:"on"`
	Set bool      `json:"set"`
	Why i18n.Text `json:"why"`
}

// Conflict is a setting made by someone else that fights with ours.
type Conflict struct {
	File    string    `json:"file"`
	Line    string    `json:"line"`
	Explain i18n.Text `json:"explain"`
	// Splits: it creates VFs at boot by itself. Harmless: it prevents nothing, or
	// it is not known to be about this card; shown for information.
	Splits   bool `json:"splits,omitempty"`
	Harmless bool `json:"harmless,omitempty"`
}

// ServiceState is the unit that provisions the cards before the guests start.
type ServiceState struct {
	Installed bool   `json:"installed"`
	Enabled   bool   `json:"enabled"`
	Failed    bool   `json:"failed"`
	Outdated  bool   `json:"outdated"`         // installed binary differs from this one
	Legacy    string `json:"legacy,omitempty"` // another provisioner, e.g. "arc-sriov.service"
}

// Check is the outcome of a diagnostic rule.
type Check struct {
	ID     string    `json:"id"`
	GPU    string    `json:"gpu,omitempty"`
	Area   string    `json:"area"`   // "platform", "pci", "firmware", "driver", "sriov", "thermal", "guests", "app"
	Status string    `json:"status"` // "ok", "info", "warn", "fail"
	Title  i18n.Text `json:"title"`
	Detail i18n.Text `json:"detail"`
	Fix    i18n.Text `json:"fix"`
	// Evidence is the raw data behind the verdict.
	Evidence string `json:"evidence,omitempty"`
	// Page of the UI where it is solved: "sriov", "firmware", "boot", "tuning".
	Page string `json:"page,omitempty"`
}

// Logs is what the system has written about a card since a boot.
type Logs struct {
	// Rev changes when there is something new. Asked for the one it has, the server
	// only answers Same.
	Rev  string `json:"rev"`
	Same bool   `json:"same,omitempty"`

	Lines []LogLine `json:"lines"`
	// Means explains the lines, by LogLine.Means.
	Means   map[string]LogMeaning `json:"means"`
	Sources []LogSource           `json:"sources"`
	Boots   []LogBoot             `json:"boots"` // latest first
	// Unlisted: which boots there are could not be read. It is tried again.
	Unlisted bool `json:"unlisted,omitempty"`
	// Found is what is worth a look among all the lines, also among those left out: the
	// worst first.
	Found []LogFinding `json:"found"`
	// Unknown is how many different messages were written as warnings or errors and
	// nobody has explained. Failed is how many changes by Cefiro went wrong.
	Unknown int `json:"unknown,omitempty"`
	Failed  int `json:"failed,omitempty"`
	// Whole: everything is there from the start of that boot. If not, some lines are no
	// longer kept, or could not be read.
	Whole bool `json:"whole"`
	// More: the end is still to be read. Asking again goes on.
	More bool `json:"more,omitempty"`
	// Over: all of an earlier boot has been read, and there is nothing else to ask for.
	Over bool `json:"over,omitempty"`
	// Cut is how many lines were left out: of the oldest, those that matter least.
	Cut int `json:"cut,omitempty"`
}

// LogFinding is something that stands out of the lines.
type LogFinding struct {
	Means string `json:"means"` // the key of its explanation
	Level string `json:"level"` // "serious" or "warn"
	Count int    `json:"count"`
	// Unwritten is how many more of that kind the kernel says that it left out.
	Unwritten int   `json:"unwritten,omitempty"`
	Last      int64 `json:"last"`
	VFs       []int `json:"vfs"`
	Unsure    bool  `json:"unsure,omitempty"` // as in LogLine
}

// LogLine is something that was written about a card, once or several times in a row.
type LogLine struct {
	T      int64  `json:"t"` // ms since epoch, 0 when unknown
	Source string `json:"source"`
	// Level is what it means for the person, not what whoever wrote it thought:
	// "serious", "warn", "info" (worth knowing) or "ok" (normal).
	Level string `json:"level"`
	Topic string `json:"topic"`
	Text  string `json:"text"`
	// VF is the partition it is about, 0 for the card itself or the whole machine.
	VF    int   `json:"vf,omitempty"`
	Count int   `json:"count,omitempty"` // when more than one
	Last  int64 `json:"last,omitempty"`  // when the last of them was written
	// Means is the key of its explanation. Without one, nobody has explained it yet.
	Means string `json:"means,omitempty"`
	// Unsure: it does not say which device or machine it is about, and it may be another.
	Unsure bool `json:"unsure,omitempty"`
	// Own is what Cefiro says it did, instead of Text.
	Own *i18n.Text `json:"own,omitempty"`
}

// LogMeaning is what a line says, in plain words.
type LogMeaning struct {
	Text i18n.Text `json:"text"`
	Do   i18n.Text `json:"do"` // empty when there is nothing to do
	// Harmless: it sounds bad and it is not.
	Harmless bool   `json:"harmless,omitempty"`
	Page     string `json:"page,omitempty"` // where Cefiro solves it
}

// LogSource is one of the places that are read.
type LogSource struct {
	ID string `json:"id"` // "kernel", "guests", "fwupd", "cefiro"
	// Command shows the same on a terminal of the host.
	Command string    `json:"command,omitempty"`
	Reason  i18n.Text `json:"reason"` // why there is nothing from it
}

// LogBoot is a period between the start of the machine and its end.
type LogBoot struct {
	N     int   `json:"n"` // 0 is the current one, -1 the one before
	First int64 `json:"first"`
	Last  int64 `json:"last"`
}

// Sample is one telemetry reading of a card.
type Sample struct {
	T   int64  `json:"t"` // ms since epoch
	BDF string `json:"bdf"`
	// Mode: "live"; "idle" (reading slowly on purpose, so the card can rest);
	// "asleep" (the card is suspended and was not touched); "off" (no xe driver);
	// "silent" (it does not answer, or its firmware is being written). The last three
	// have no figures.
	Mode string `json:"mode"`

	Temps   []Temp     `json:"temps"`
	Fans    []Fan      `json:"fans"`
	Power   Power      `json:"power"`
	GTs     []GT       `json:"gts"`
	VRAM    VRAM       `json:"vram"`
	Engines []Engine   `json:"engines"`
	Funcs   []Function `json:"funcs"` // engine use by the host (0) and each VF
	PCIe    PCIeRate   `json:"pcie"`
	Clients []Client   `json:"clients"` // host processes using the card
	// Hot: the GPU is above the temperature at which the person wants a warning, or
	// was when the card fell silent.
	Hot bool `json:"hot,omitempty"`
}

// Temp is a temperature sensor.
type Temp struct {
	Key   string  `json:"key"` // "pkg", "vram", "mctrl", "pcie", "vram_ch_0", "vr_gt"
	C     float64 `json:"c"`
	CritC float64 `json:"critC,omitempty"`
	// Stale: the value has frozen, as happens while the GPU sleeps.
	Stale bool `json:"stale,omitempty"`
}

// Fan is a fan.
type Fan struct {
	N   int `json:"n"`
	RPM int `json:"rpm"`
}

// Power in watts. A nil field is not available.
type Power struct {
	Card *float64 `json:"card"`
	Pkg  *float64 `json:"pkg"`
	VRAM *float64 `json:"vram"`
	Cap  *float64 `json:"cap"`
	// PkgSuspect: the chip claims more than the whole card (golden FWDATA quirk).
	PkgSuspect bool `json:"pkgSuspect,omitempty"`
}

// GT is a graphics tile: 0 renders and computes, 1 is the media engine.
type GT struct {
	N        int      `json:"n"`
	ActMHz   int      `json:"actMhz"`
	ReqMHz   int      `json:"reqMhz"`
	IdlePct  *float64 `json:"idlePct"` // unknown right after a load
	Idle     bool     `json:"idle"`
	Throttle []string `json:"throttle"` // "pl2", "thermal"... and "fw_60c", deduced: see telemetry.FW60C
}

// VRAM use.
type VRAM struct {
	Total int64    `json:"total"`
	Used  int64    `json:"used"` // -1 unknown; includes what the VFs have reserved
	MHz   *float64 `json:"mhz"`
	GBps  *float64 `json:"gbps"`
}

// Engine use, 0 to 100.
type Engine struct {
	Class string  `json:"class"` // "render", "compute", "copy", "decode", "enhance"
	Pct   float64 `json:"pct"`
}

// Function is the engine use of the host (N = 0) or a VF.
type Function struct {
	N       int      `json:"n"`
	Engines []Engine `json:"engines"`
}

// PCIeRate in MB/s.
type PCIeRate struct {
	RxMBps *float64 `json:"rxMbps"`
	TxMBps *float64 `json:"txMbps"`
}

// Client is a host process using the card.
type Client struct {
	PID     int      `json:"pid"`
	Name    string   `json:"name"`
	VRAM    int64    `json:"vram"`
	Engines []Engine `json:"engines"`
}

// History is a set of aligned series. A null value is a gap.
type History struct {
	From int64 `json:"from"` // ms
	Step int64 `json:"step"` // ms
	// Keys: "temp.pkg", "power.card", "fan.1", "clock.0", "engine.render",
	// "vram.used", "pcie.rx", "vf.3" (busiest engine of VF 3), ...
	Series map[string][]*float32 `json:"series"`
	// Now is the latest reading of each series, whatever the period, or null once it
	// says nothing about the present: the card sleeps or does not answer, or something
	// else has it.
	Now map[string]*float32 `json:"now"`
}
