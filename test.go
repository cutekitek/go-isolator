package main

import "os"

func openFile() {
	f, err := os.Open("/home/andrey.linux/sandbox-test/main.go")
	if err != nil {
		panic(err)
	}
	defer f.Close()
}