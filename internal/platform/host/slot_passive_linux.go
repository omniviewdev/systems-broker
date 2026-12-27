//go:build linux

package host

import (
	"cmp"
	"maps"
	"slices"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// minAgreeingBays is the number of distinct bays in which kernel component
// links and HBA bay numbers must agree before their scales count as one.
const minAgreeingBays = 2

// kernelLink is a kernel enclosure component's slot and the drive it links.
type kernelLink struct {
	drive *v1.PhysicalDrive
	slot  uint32
}

// passiveSlots lists an enclosure that no processor of which was read over
// SES, from evidence that sends no command: kernel enclosure components (with
// their slot and device link) and HBA firmware bays of drive paths. The
// kernel builds its links from page 10 when devices are added and keeps stale
// addresses for INVALID descriptors; the HBA bay is read from the drive's
// current end device. Their numbers form one scale only when they agree for
// every linked drive, in at least two bays. Then a slot names a drive only
// when both readers place it there. On disagreement nothing is named. Without
// agreement the HBA numbering (not verified) is listed, else the kernel's.
func (g *linuxEnclosureGroup) passiveSlots(
	processors []*linuxProcessor, drives *linuxDrives, baysOf map[*v1.PhysicalDrive][]firmwareBay,
) {
	kernel := g.kernelComponents(processors, drives)
	// An enclosure can carry several HBA firmware identifiers (one per IOM);
	// every claimant of a bay number under any of them stays on that bay.
	hba := map[uint32][]*v1.PhysicalDrive{}
	for _, at := range slices.SortedFunc(maps.Keys(drives.byBay), compareBay) {
		if !slices.Contains(g.ids, at.enclosure) {
			continue
		}
		for _, drive := range drives.byBay[at] {
			if !slices.Contains(hba[at.bay], drive) {
				hba[at.bay] = append(hba[at.bay], drive)
			}
		}
	}
	defer func() { // a stable record order
		slices.SortFunc(g.views, func(a, b *linuxSlotView) int {
			return cmp.Compare(a.slot.GetSlotNumber(), b.slot.GetSlotNumber())
		})
	}()
	agreeing, disagree := g.agreement(kernel.links, baysOf)
	switch {
	case len(kernel.slots) != 0 && len(hba) != 0 && disagree:
		g.enclosure.Conflicts = appendUnique(g.enclosure.GetConflicts(), kernelFirmwareDisagree)
		g.listKernelSlots(kernel)
	case len(kernel.slots) != 0 && len(hba) != 0 && agreeing >= minAgreeingBays:
		g.listAgreedSlots(kernel, hba)
	case len(hba) != 0:
		g.scale = v1.SlotNumberSource_SLOT_NUMBER_SOURCE_FIRMWARE
		for _, bay := range slices.Sorted(maps.Keys(hba)) {
			g.firmwareView(bay, v1.SlotNumberSource_SLOT_NUMBER_SOURCE_FIRMWARE).addAll(hba[bay],
				v1.SlotJoin_SLOT_JOIN_FIRMWARE_BAY)
		}
		g.kernelContradictions(kernel)
	case len(kernel.slots) != 0:
		g.listKernelSlots(kernel)
	}
}

// kernelContradictions marks HBA-numbered slots whose number the kernel
// links to another drive. The scales are not proven equal, but a kernel link
// to a different drive at the same number is still contradicting evidence.
func (g *linuxEnclosureGroup) kernelContradictions(kernel passiveKernel) {
	for _, l := range kernel.links {
		for _, v := range g.views {
			if v.slot.GetSlotNumber() != l.slot {
				continue
			}
			for _, drive := range v.drives() {
				if drive != l.drive {
					v.conflict("the kernel links drive " + l.drive.GetDrive().GetKey() + " at this number")
				}
			}
		}
	}
}

// passiveKernel is the kernel enclosure component evidence of one enclosure.
type passiveKernel struct {
	slots     map[uint32]bool
	duplicate map[uint32]bool // a slot number repeated within one processor
	links     []kernelLink
}

func (g *linuxEnclosureGroup) kernelComponents(processors []*linuxProcessor, drives *linuxDrives) passiveKernel {
	kernel := passiveKernel{slots: map[uint32]bool{}, duplicate: map[uint32]bool{}}
	for _, i := range g.members {
		seen := map[uint32]bool{}
		for _, c := range processors[i].components {
			kernel.duplicate[c.slot] = kernel.duplicate[c.slot] || seen[c.slot]
			seen[c.slot], kernel.slots[c.slot] = true, true
			if drive := drives.byDevice[c.device]; c.device != "" && drive != nil {
				kernel.links = append(kernel.links, kernelLink{drive, c.slot})
			}
		}
	}
	return kernel
}

// listAgreedSlots lists every component on the agreed scale; a slot names a
// drive only when the component links it and the HBA numbers it there.
func (g *linuxEnclosureGroup) listAgreedSlots(kernel passiveKernel, hba map[uint32][]*v1.PhysicalDrive) {
	g.scale = v1.SlotNumberSource_SLOT_NUMBER_SOURCE_KERNEL_AND_FIRMWARE
	for slot := range kernel.slots {
		v := g.firmwareView(slot, v1.SlotNumberSource_SLOT_NUMBER_SOURCE_KERNEL_AND_FIRMWARE)
		if kernel.duplicate[slot] {
			v.conflict(duplicateKernelSlot)
		}
	}
	numbered := map[*v1.PhysicalDrive]bool{}
	for _, claimants := range hba {
		for _, drive := range claimants {
			numbered[drive] = true
		}
	}
	for _, l := range kernel.links {
		v := g.firmwareView(l.slot, v1.SlotNumberSource_SLOT_NUMBER_SOURCE_KERNEL_AND_FIRMWARE)
		v.add(l.drive, v1.SlotJoin_SLOT_JOIN_KERNEL_LINK)
		if !numbered[l.drive] {
			// Only the kernel places this drive: not enough on its own.
			v.conflict("the HBA does not number drive " + l.drive.GetDrive().GetKey() + "; only the kernel places it")
		}
	}
	for _, bay := range slices.Sorted(maps.Keys(hba)) {
		claimants := hba[bay]
		v := g.firmwareView(bay, v1.SlotNumberSource_SLOT_NUMBER_SOURCE_FIRMWARE)
		v.addAll(claimants, v1.SlotJoin_SLOT_JOIN_FIRMWARE_BAY)
		linked := slices.ContainsFunc(v.candidates, func(c slotCandidate) bool {
			return c.join == v1.SlotJoin_SLOT_JOIN_KERNEL_LINK
		})
		if !linked {
			// Only the HBA places this drive: not enough where the kernel can confirm it.
			v.conflict("the kernel does not link drive " + claimants[0].GetDrive().GetKey() +
				"; only the HBA bay number places it")
		}
	}
}

// agreement counts distinct bays in which a linked drive's HBA bay in this
// enclosure equals the component slot, and reports a linked drive whose HBA
// bays in this enclosure differ. A linked drive the HBA does not number in
// this enclosure neither agrees nor contradicts; listAgreedSlots gives its
// own slot a conflict.
func (g *linuxEnclosureGroup) agreement(
	links []kernelLink, baysOf map[*v1.PhysicalDrive][]firmwareBay,
) (int, bool) {
	agree := map[uint32]bool{}
	for _, l := range links {
		for _, at := range baysOf[l.drive] {
			if !slices.Contains(g.ids, at.enclosure) {
				continue
			}
			if at.bay != l.slot {
				return 0, true
			}
			agree[at.bay] = true
		}
	}
	return len(agree), false
}

// listKernelSlots lists kernel component numbers (key "k"); they name no drive.
func (g *linuxEnclosureGroup) listKernelSlots(kernel passiveKernel) {
	g.scale = v1.SlotNumberSource_SLOT_NUMBER_SOURCE_KERNEL
	for slot := range kernel.slots {
		v := g.numberedView("k", slot, v1.SlotNumberSource_SLOT_NUMBER_SOURCE_KERNEL)
		if kernel.duplicate[slot] {
			v.conflict(duplicateKernelSlot)
		}
	}
}
