// SPDX-License-Identifier: GPL-2.0-or-later

//go:build !windows && !darwin

package mf

// Video decodes on Windows and macOS only: no decoder, no GPU.

func initThread() error                        { return nil }
func listGPUs() []*GPU                         { return nil }
func openMFT(Codec, *GPU) (backend, error)     { return nil, ErrNoDecoder }
func probeInput(Codec, uint32) (string, error) { return "", ErrNoDecoder }
