// SPDX-License-Identifier: GPL-2.0-or-later

//go:build windows

package viewer

import "github.com/si-mods/MyVNC/rdp"

// Media Foundation decodes the RDP graphics pipeline's H.264 on Windows, so
// the pipeline is offered to servers in pure-Go RDP sessions.
func init() { rdp.SetH264Decoder(OpenMFH264) }
