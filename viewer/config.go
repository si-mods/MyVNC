// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/rfb/ard/media"
	"github.com/si-mods/MyVNC/rfb/decode"
)

// Encodings are those the user can prefer. "Auto" is TigerVNC's
// AutoSelect (rfb.Options.AutoSelect); "H.264" is there where it decodes.
func Encodings() []string { return encodings(decode.H264Available(), decode.AV1Available()) }

func encodings(h264, av1 bool) []string {
	l := []string{"Auto", "Tight", "ZRLE", "Hextile", "Raw"}
	if h264 {
		l = append(l, "H.264")
	}
	if av1 {
		l = append(l, "AV1")
	}
	return l
}

var encodingNumbers = map[string]int32{
	"Auto": rfb.EncodingTight, "Tight": rfb.EncodingTight, "ZRLE": rfb.EncodingZRLE,
	"Hextile": rfb.EncodingHextile, "Raw": rfb.EncodingRaw, "H.264": rfb.EncodingH264,
	"AV1": rfb.EncodingAV1,
}

// MaxServers is the maximum number of saved servers kept in Config.Servers.
const MaxServers = 500

// DefaultHiddenDesktopPort is the default TCP port for the Windows hidden-desktop VNC server.
const DefaultHiddenDesktopPort = 5901

// Config is what MyVNC saves between runs.
type Config struct {
	Servers    []string // most recent first
	Username   string
	Remember   bool // remember passwords
	ViewOnly   bool
	Shared     bool
	Encoding   string // one of Encodings
	Profile    string // LAN, WAN or Mobile; a preset, not enforced
	Quality    int    // JPEG quality level 0-9
	Compress   int    // compression level 0-9
	FullScreen bool
	// FullScreenDisplay is the label of the display to go full screen
	// on; "" is the one the window is on.
	FullScreenDisplay string
	Scaling           string // one of Scalings
	Zoom              int    // percent, 50-200, for Scaling "Zoom"
	DynamicResolution bool   // the remote desktop follows the window (TigerVNC's RemoteResize)
	Reconnect         bool   // after an unexpected disconnect
	ClipboardKiB      int    // largest server clipboard accepted
	HighPerformance   bool   // ask a Mac for ARD High Performance, on (re)connect
	MaxFPS            int    // High Performance pictures shown per second, 0 unlimited
	MaxKbps           int    // High Performance bitrate cap, 0 adaptive
	GOP               int    // asked-for keyframe interval in pictures, 0 off
	// TwoDisplays asks High Performance for two side-by-side virtual
	// displays of the window's size each, instead of one; only an ARD
	// Mac takes it (SetDisplayConfiguration).
	TwoDisplays bool
	Orientation int // clockwise display rotation: 0, 90, 180 or 270
	// VideoDecoding is one of VideoDecodings: where High Performance and
	// H.264 video is decoded, on (re)connect.
	VideoDecoding string
	// ARDCodec selects the ARD High Performance codec preference: ""
	// (Automatic), "hevc" (HEVC 4:4:4), or "h264" (H.264 4:2:0).
	ARDCodec string
	// UpdateChannel is which releases the app updates to: "stable", "beta",
	// or "" while the user has not chosen, which follows the installed
	// version (EffectiveUpdateChannel).
	UpdateChannel string
	// CompanionMode controls in-session Mac Companion (MDP) discovery during
	// VNC/ARD sessions: "auto" (detect MDP and offer a calm switch banner) or
	// "off" (never probe for MDP on VNC/ARD sessions). Direct mdp://
	// connections always use MDP regardless of this setting.
	CompanionMode string
	// CompanionPort is the TCP port probed for Mac Companion (default 5910).
	CompanionPort int
	// CompanionFPS is the target max refresh rate requested from Mac Companion
	// (60 or 120, clamped to 30..120; default 120).
	CompanionFPS int
	// SecureOnly refuses the security types that send credentials or
	// the session unprotected (SecTypesSecure).
	SecureOnly bool
	// Unencrypted lists the servers the user lets have a password over
	// an unencrypted connection without asking.
	Unencrypted []string
	// Computers describes the servers of Servers, by server.
	Computers           map[string]Computer
	PillPos             float64 // where the session handle sits, 0-1 across the window
	Stats               bool    // show the statistics overlay
	EmulateMiddleButton bool
	AcceptClipboard     bool   // take the server's clipboard
	SendClipboard       bool   // give the server the local clipboard
	Language            string // of the UI, as "zh-Hans"; "" follows the system
	Theme               string // "", "light" or "dark"; "" follows the system
	WheelLines          int    // lines one wheel notch scrolls, 0 follows the system
	// MCPEnabled lets "MyVNC --mcp" serve agents; off unless set.
	MCPEnabled bool
	// HiddenDesktopEnabled starts the Windows hidden-desktop VNC server
	// in-process when MyVNC runs.
	HiddenDesktopEnabled    bool
	HiddenDesktopApp        string // "ego", "none", or "custom"
	HiddenDesktopCustomCmd  string
	HiddenDesktopResolution string // "1280x800", "1920x1080", or "2560x1440"
	HiddenDesktopLAN        bool   // listen on 0.0.0.0 instead of 127.0.0.1
	HiddenDesktopPort       int    // default 5901
	// MacHostEnabled starts the bundled macOS Companion Host (myvnc-host)
	// when MyVNC runs on macOS.
	MacHostEnabled          bool
	MacHostPort             int    // default 5910
	MacHostCodec            string // "hevc" or "h264"
	MacHostFPS              int    // 60 or 120
	MacHostVirtualDisplay   bool   // create virtual display (default true)
	MacHostAudio            bool   // stream system audio (default true)
	MacHostCurtain          *bool  `json:",omitempty"` // cover physical Mac displays during remote MDP session; nil means true
	MacHostLockOnDisconnect bool   `json:",omitempty"` // lock Mac automatically when MDP session disconnects
	MacHostLidAwake         bool   `json:",omitempty"` // keep clamshell MacBook awake during MDP session (power helper)
	MacHostLaunchAtLogin    bool   `json:",omitempty"` // register LaunchAgent for login start & crash keepalive
	MacHostAdaptiveFPS      *bool  `json:",omitempty"` // nil defaults to true (idle 30fps + refined still picture)
}

// Computer is what the home view knows of a server.
type Computer struct {
	Name string // the desktop name it last gave
	// Alias is the user's own friendly name for the computer; when set it
	// takes precedence over Name and is not overwritten by the server.
	Alias    string    `json:",omitempty"`
	Username string    `json:",omitempty"` // the account it last authenticated with
	Last     time.Time // last connected; zero in configs of v0.0.1, which kept none
	// Never is set when a connection failed and none ever succeeded; a
	// computer with no Last and no Never connected before v0.0.2 kept the
	// time, so the home view says nothing of it.
	Never bool `json:",omitempty"`
	// Width and Height fix the size of a Remote Desktop session; zero
	// follows the window. Scale is its desktop scale in percent; zero
	// follows this PC.
	Width  int `json:",omitempty"`
	Height int `json:",omitempty"`
	Scale  int `json:",omitempty"`
	// LocalScale makes the desktop smaller by the scale and has this PC
	// scale the picture up, for servers that ignore the desktop scale.
	LocalScale bool `json:",omitempty"`
	// Auth pins the authentication: AuthAuto follows the server's order,
	// AuthARD asks for the Mac's account, AuthVNC for the VNC password.
	Auth string `json:",omitempty"`
}

// SecurityAllowList is the rfb security allow-list for server: the command
// line's SecurityTypes (cli) first, then the computer's own Auth, then the
// scheme's pin (pinned); nil when none is set, so the server's advertised
// order decides. SecureOnly keeps only SecTypesSecure whichever lists are
// set, so a weak type can never come back through a pin.
func (c *Config) SecurityAllowList(server string, cli, pinned []uint32) []uint32 {
	lists := [][]uint32{cli, AuthSecTypes(c.Computers[server].Auth), pinned}
	if c.SecureOnly {
		out := slices.Clone(SecTypesSecure)
		for _, l := range lists {
			if l != nil {
				out = slices.DeleteFunc(out, func(st uint32) bool { return !slices.Contains(l, st) })
			}
		}
		return out
	}
	for _, l := range lists {
		if l != nil {
			return l
		}
	}
	return nil
}

// DisplayName is the name shown for c: the user's friendly name if set,
// else the last desktop name reported by the server.
func (c Computer) DisplayName() string {
	if c.Alias != "" {
		return c.Alias
	}
	return c.Name
}

// VideoDecodings are the choices of where video is decoded: the GPU when
// it decodes the stream, the GPU, the CPU (mf.Auto, Hardware, Software).
var VideoDecodings = []string{"Auto", "Hardware", "Software"}

// DecoderMode is VideoDecoding for package mf.
func (c *Config) DecoderMode() mf.Mode {
	m, _ := mf.ParseMode(c.VideoDecoding)
	return m
}

// ARDCodecs are the choices for ARDCodec: "" (Auto), "hevc", and "h264".
var ARDCodecs = []string{"", "hevc", "h264"}

// NormalizeARDCodec canonicalizes s to one of ARDCodecs, returning "" for any
// unknown value.
func NormalizeARDCodec(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "hevc":
		return "hevc"
	case "h264":
		return "h264"
	default:
		return ""
	}
}

// OfferCodecs returns the media.Offer codecs implied by ARDCodec.
func (c *Config) OfferCodecs() []media.Codec {
	switch NormalizeARDCodec(c.ARDCodec) {
	case "hevc":
		return []media.Codec{media.HEVC}
	case "h264":
		return []media.Codec{media.H264}
	default:
		return nil
	}
}

// UpdateChannels are the choices for UpdateChannel.
var UpdateChannels = []string{"stable", "beta"}

// EffectiveUpdateChannel returns the user's update channel, else that of
// the installed version: beta for one such as 1.0.0-beta.1.
func (c *Config) EffectiveUpdateChannel(version string) string {
	if slices.Contains(UpdateChannels, c.UpdateChannel) {
		return c.UpdateChannel
	}
	if IsPrerelease(version) {
		return "beta"
	}
	return "stable"
}

// IsPrerelease reports whether version is one such as 1.0.0-beta.1.
func IsPrerelease(version string) bool {
	v, _, _ := strings.Cut(version, "+")
	return strings.Contains(v, "-")
}

// CompanionModes are the choices for CompanionMode: "auto" and "off".
var CompanionModes = []string{"auto", "off"}

// CompanionFPSOptions are the frame rate presets exposed in Settings.
var CompanionFPSOptions = []int{60, 120}

// NormalizeCompanionMode canonicalizes s to one of CompanionModes, defaulting
// empty, legacy ("only"), or unknown values to "auto".
func NormalizeCompanionMode(s string) string {
	if strings.EqualFold(strings.TrimSpace(s), "off") {
		return "off"
	}
	return "auto"
}

// EffectiveCompanionMode returns the normalized Mac Companion mode.
func (c *Config) EffectiveCompanionMode() string {
	return NormalizeCompanionMode(c.CompanionMode)
}

// EffectiveCompanionPort returns the Mac Companion TCP port, defaulting to
// companion.DefaultPort (5910) when unset or out of range.
func (c *Config) EffectiveCompanionPort() int {
	if c.CompanionPort >= 1 && c.CompanionPort <= 65535 {
		return c.CompanionPort
	}
	return companion.DefaultPort
}

// EffectiveCompanionFPS returns the Mac Companion target max frame rate,
// defaulting to 120 when unset and clamping explicit values to 30..120.
func (c *Config) EffectiveCompanionFPS() int {
	if c.CompanionFPS <= 0 {
		return 120
	}
	return min(max(c.CompanionFPS, 30), 120)
}

// EffectiveMacHostCodec returns the normalized macOS Companion Host codec
// ("hevc" or "h264", defaulting to "hevc").
func (c *Config) EffectiveMacHostCodec() string {
	if strings.EqualFold(strings.TrimSpace(c.MacHostCodec), "h264") {
		return "h264"
	}
	return "hevc"
}

// EffectiveMacHostFPS returns the normalized macOS Companion Host frame rate
// cap (60 or 120, defaulting to 60).
func (c *Config) EffectiveMacHostFPS() int {
	if c.MacHostFPS >= 120 {
		return 120
	}
	return 60
}

// EffectiveMacHostAdaptiveFPS reports whether the macOS Companion Host uses
// adaptive idle frame pacing and refinement of a still picture (defaults to true
// when MacHostAdaptiveFPS is nil).
func (c *Config) EffectiveMacHostAdaptiveFPS() bool {
	if c.MacHostAdaptiveFPS == nil {
		return true
	}
	return *c.MacHostAdaptiveFPS
}

// EffectiveMacHostCurtain reports whether the Mac's own displays are covered
// during a session. On unless switched off: a remote session must not show
// what happens to whoever is near the Mac.
func (c *Config) EffectiveMacHostCurtain() bool {
	return c.MacHostCurtain == nil || *c.MacHostCurtain
}

// Scalings are the ways the remote screen fits the window.
var Scalings = []string{"Fit", "1:1", "Zoom"}

// Profiles are the bandwidth presets. A profile is applied once, when
// chosen; later manual changes are not tracked as a custom profile.
var Profiles = []string{"LAN", "WAN", "Mobile"}

// ApplyProfile sets the settings a profile bundles. High Performance is
// left on so an ARD server can use it; non-ARD servers ignore it.
func (c *Config) ApplyProfile(profile string) {
	c.Profile = profile
	switch profile {
	case "WAN":
		c.HighPerformance, c.Encoding = true, "Auto"
		c.Quality, c.Compress = 6, 4
		c.MaxFPS, c.MaxKbps, c.GOP = 30, 15000, 60
	case "Mobile":
		c.HighPerformance, c.Encoding = true, "Auto"
		c.Quality, c.Compress = 4, 6
		c.MaxFPS, c.MaxKbps, c.GOP = 30, 8000, 120
	default:
		c.Profile = "LAN"
		c.HighPerformance, c.Encoding = true, "Auto"
		c.Quality, c.Compress = 8, 2
		c.MaxFPS, c.MaxKbps, c.GOP = 0, 0, 0
	}
}

// DefaultConfig has TigerVNC's defaults.
func DefaultConfig() Config {
	return Config{Encoding: "Auto", Profile: "LAN", Quality: 8, Compress: 2, Scaling: "Fit", Zoom: 100,
		DynamicResolution: true, HighPerformance: true, VideoDecoding: "Auto",
		CompanionMode: "auto", CompanionPort: companion.DefaultPort, CompanionFPS: 120,
		Reconnect: true, ClipboardKiB: 256, PillPos: 0.5, AcceptClipboard: true, SendClipboard: true,
		HiddenDesktopApp: "ego", HiddenDesktopResolution: "1920x1080", HiddenDesktopPort: DefaultHiddenDesktopPort,
		MacHostPort: companion.DefaultPort, MacHostCodec: "hevc", MacHostFPS: 60,
		MacHostVirtualDisplay: true, MacHostAudio: true}
}

// LoadConfig reads path; a missing file gives the defaults.
func LoadConfig(path string) (Config, error) {
	c := DefaultConfig()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if _, ok := encodingNumbers[c.Encoding]; !ok || c.Encoding == "AV1" && !decode.AV1Available() {
		c.Encoding = "Auto"
	}
	if !slices.Contains(Profiles, c.Profile) {
		c.Profile = "LAN"
	}
	c.Quality = min(max(c.Quality, 0), 9)
	c.Compress = min(max(c.Compress, 0), 9)
	c.MaxFPS = min(max(c.MaxFPS, 0), 240)
	c.MaxKbps = min(max(c.MaxKbps, 0), 60000)
	c.GOP = min(max(c.GOP, 0), 3600)
	if c.Orientation%90 != 0 || c.Orientation < 0 || c.Orientation >= 360 {
		c.Orientation = 0
	}
	if !slices.Contains(VideoDecodings, c.VideoDecoding) {
		c.VideoDecoding = "Auto"
	}
	c.ARDCodec = NormalizeARDCodec(c.ARDCodec)
	if !slices.Contains(UpdateChannels, c.UpdateChannel) {
		c.UpdateChannel = ""
	}
	c.CompanionMode = NormalizeCompanionMode(c.CompanionMode)
	c.CompanionPort = c.EffectiveCompanionPort()
	c.CompanionFPS = c.EffectiveCompanionFPS()
	if c.Theme != "" && c.Theme != "light" && c.Theme != "dark" {
		c.Theme = ""
	}
	if !slices.Contains(Scalings, c.Scaling) {
		c.Scaling = "Fit"
	}
	c.Zoom = min(max(c.Zoom, 50), 200)
	c.ClipboardKiB = min(max(c.ClipboardKiB, 1), 64*1024)
	c.PillPos = min(max(c.PillPos, 0), 1)
	switch c.HiddenDesktopApp {
	case "ego", "none", "custom":
	default:
		c.HiddenDesktopApp = "ego"
	}
	if strings.TrimSpace(c.HiddenDesktopResolution) == "" {
		c.HiddenDesktopResolution = "1920x1080"
	}
	if c.HiddenDesktopPort < 1024 || c.HiddenDesktopPort > 65535 {
		c.HiddenDesktopPort = DefaultHiddenDesktopPort
	}
	if c.MacHostPort < 1024 || c.MacHostPort > 65535 {
		c.MacHostPort = companion.DefaultPort
	}
	c.MacHostCodec = c.EffectiveMacHostCodec()
	c.MacHostFPS = c.EffectiveMacHostFPS()
	c.WheelLines = min(max(c.WheelLines, 0), 15)
	return c, err
}

// Save writes the config to path.
func (c *Config) Save(path string) error { return writeJSON(path, c) }

// ServerEntry is a snapshot of a saved server and its optional metadata,
// used to restore a removed entry on undo.
type ServerEntry struct {
	Address  string
	Computer Computer
	HasMeta  bool
}

// AddServer moves server to the front of the recent list.
func (c *Config) AddServer(server string) {
	c.Servers = slices.DeleteFunc(c.Servers, func(s string) bool { return s == server })
	c.Servers = slices.Insert(c.Servers, 0, server)
	if len(c.Servers) > MaxServers {
		for _, evicted := range c.Servers[MaxServers:] {
			delete(c.Computers, evicted)
		}
		c.Servers = c.Servers[:MaxServers]
	}
}

// RemoveServer forgets a saved connection and its card metadata.
func (c *Config) RemoveServer(server string) {
	c.Servers = slices.DeleteFunc(c.Servers, func(s string) bool { return s == server })
	delete(c.Computers, server)
}

// RemoveServerEntry removes addr from Servers and Computers and returns the
// removed snapshot and its original index so the deletion can be undone.
func (c *Config) RemoveServerEntry(addr string) (ServerEntry, int, bool) {
	idx := slices.Index(c.Servers, addr)
	if idx < 0 {
		return ServerEntry{}, -1, false
	}
	meta, hasMeta := c.Computers[addr]
	c.RemoveServer(addr)
	return ServerEntry{
		Address:  addr,
		Computer: meta,
		HasMeta:  hasMeta,
	}, idx, true
}

// RestoreServerEntry reinserts a previously removed server at idx (clamped to
// [0, len(Servers)]) if entry.Address is non-empty and not already in Servers.
// It returns true if the entry is restored and retained within MaxServers.
func (c *Config) RestoreServerEntry(entry ServerEntry, idx int) bool {
	if entry.Address == "" || slices.Contains(c.Servers, entry.Address) {
		return false
	}
	idx = min(max(idx, 0), len(c.Servers))
	c.Servers = slices.Insert(c.Servers, idx, entry.Address)
	if entry.HasMeta || entry.Computer != (Computer{}) {
		if c.Computers == nil {
			c.Computers = map[string]Computer{}
		}
		c.Computers[entry.Address] = entry.Computer
	}
	if len(c.Servers) > MaxServers {
		for _, evicted := range c.Servers[MaxServers:] {
			delete(c.Computers, evicted)
		}
		c.Servers = c.Servers[:MaxServers]
	}
	return slices.Contains(c.Servers, entry.Address)
}

// RenameServer updates a saved connection's address in place, keeping its
// position in Servers and moving its card metadata to the new address.
func (c *Config) RenameServer(oldServer, newServer string) {
	if oldServer == newServer {
		return
	}
	for i, s := range c.Servers {
		if s == oldServer {
			c.Servers[i] = newServer
			break
		}
	}
	if comp, ok := c.Computers[oldServer]; ok {
		c.Computers[newServer] = comp
		delete(c.Computers, oldServer)
	}
}

// AutoSelect reports whether the encoding is "Auto".
func (c *Config) AutoSelect() bool { return c.Encoding == "Auto" }

// VideoMode is the PiKVM-style choice of pipeline: 0 ARD High Performance
// (WebRTC H.264), 1 H.264 over the RFB stream, 2 legacy JPEG (Tight).
func (c *Config) VideoMode() int {
	if c.HighPerformance {
		return 0
	}
	if c.Encoding == "H.264" {
		return 1
	}
	return 2
}

// SetVideoMode sets the pipeline VideoMode reads.
func (c *Config) SetVideoMode(mode int) {
	switch mode {
	case 0:
		c.HighPerformance, c.Encoding = true, "Auto"
	case 1:
		c.HighPerformance, c.Encoding = false, "H.264"
	default:
		c.HighPerformance, c.Encoding = false, "Tight"
	}
}

// EncodingList is the SetEncodings list: the preferred encoding, then
// the other decoders' from the highest number down, as TigerVNC orders
// them, and the pseudo-encodings MyVNC handles. rfb adds the ARD ones
// and leaves out those it has no decoder for (H.264 off Windows).
func (c *Config) EncodingList() []int32 {
	pref := encodingNumbers[c.Encoding]
	list := []int32{pref, rfb.EncodingCopyRect}
	for _, e := range []int32{rfb.EncodingH264, rfb.EncodingZRLE, rfb.EncodingTight, rfb.EncodingHextile, rfb.EncodingRRE, rfb.EncodingRaw} {
		if e != pref {
			list = append(list, e)
		}
	}
	if decode.AV1Available() && pref != rfb.EncodingAV1 {
		list = append(list, rfb.EncodingAV1)
	}
	return append(list,
		rfb.PseudoEncodingCursorWithAlpha, rfb.PseudoEncodingCursor,
		rfb.PseudoEncodingDesktopSize, rfb.PseudoEncodingExtendedDesktopSize,
		rfb.PseudoEncodingDesktopName, rfb.PseudoEncodingLastRect,
		rfb.PseudoEncodingExtendedClipboard, rfb.PseudoEncodingExtendedMouseButtons,
		rfb.PseudoEncodingQEMUKeyEvent,
		rfb.PseudoEncodingCompressLevel0+int32(c.Compress),
		rfb.PseudoEncodingQualityLevel0+int32(c.Quality))
}
