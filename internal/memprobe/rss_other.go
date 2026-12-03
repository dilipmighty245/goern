//go:build !linux && !darwin && !windows

package main

func peakRSS() (uint64, error) { return 0, nil }
