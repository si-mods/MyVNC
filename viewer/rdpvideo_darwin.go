// SPDX-License-Identifier: GPL-2.0-or-later

//go:build darwin

package viewer

import "github.com/si-mods/MyVNC/rdp"

// VideoToolbox decodes the RDP graphics pipeline's H.264, so the pipeline is
// offered to servers; elsewhere RDP keeps the bitmap updates.
func init() { rdp.SetH264Decoder(OpenMFH264) }
