package doctor

// rules in the order in which equals are shown.
var rules = []rule{
	{id: "app.access", host: appAccess},
	{id: "app.virtual", host: appVirtual},
	{id: "app.debugfs", host: appDebugfs},
	{id: "app.log", host: appLog},

	{id: "driver.survivability", card: driverSurvivability},
	{id: "driver.bound", card: driverBound},
	{id: "driver.separate", host: driverSeparate},
	{id: "driver.wedged", card: driverWedged},
	{id: "driver.hangs", card: driverHangs},
	{id: "driver.firmware", card: driverFirmware},
	{id: "driver.power", card: driverPower},
	{id: "driver.mei", card: driverMEI},

	{id: "platform.iommu", host: platformIOMMU},
	{id: "platform.lockdown", host: platformLockdown},
	{id: "platform.params", host: platformParams},

	{id: "pci.hang", host: pciHang},
	{id: "pci.window", card: pciWindow},
	{id: "pci.group", card: pciGroup},
	{id: "pci.rebar", card: pciReBAR},
	{id: "pci.link", card: pciLink},
	{id: "pci.errors", card: pciErrors},
	{id: "pci.ats", card: pciATS},
	{id: "pci.moved", host: pciMoved},

	{id: "firmware.fwupd", card: firmwareFwupd},
	{id: "firmware.changed", card: firmwareChanged},
	{id: "firmware.restart", card: firmwareRestart},
	{id: "firmware.vfs", card: firmwareVFs},
	{id: "firmware.update", card: firmwareUpdate},
	{id: "firmware.skew", host: firmwareSkew},

	{id: "sriov.kernel", card: sriovKernel},
	{id: "sriov.drift", card: sriovDrift},
	{id: "sriov.memory", card: sriovMemory},
	{id: "sriov.shares", card: sriovShares},
	{id: "sriov.vfs", card: sriovVFs},
	{id: "sriov.host", card: sriovHost},
	{id: "sriov.vram", card: sriovVRAM},

	{id: "guests.card", card: guestsCard},
	{id: "guests.missing", card: guestsMissing},
	{id: "guests.order", host: guestsOrder},
	{id: "guests.reflash", card: guestsReflash},
	{id: "guests.pcie", host: guestsPCIe},
	{id: "guests.windows", host: guestsWindows},

	{id: "boot.service", host: bootService},
	{id: "boot.twice", host: bootTwice},
	{id: "boot.conflicts", card: bootConflicts},
	{id: "boot.pending", card: bootPending},

	{id: "thermal.temp", card: thermalTemp},
	{id: "thermal.throttle", card: thermalThrottle},
	{id: "thermal.idle", card: thermalIdle},
	{id: "thermal.sensor", card: thermalSensor},
	{id: "thermal.aspm", card: thermalASPM},
	{id: "thermal.awake", card: thermalAwake},
	{id: "thermal.tuning", card: thermalTuning},
	{id: "thermal.hold", card: thermalHold},
}
