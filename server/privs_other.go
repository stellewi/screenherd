//go:build !linux

package main

func dropToOwner(string) error { return nil }
