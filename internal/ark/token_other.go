// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
//go:build !windows

package ark

func defaultTokenProtector() TokenProtector {
	return PlainProtector{}
}
