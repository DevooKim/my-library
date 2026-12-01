package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"

	"my-library/server/internal/api"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	if len(os.Args) > 2 {
		return fmt.Errorf("usage: openapi [output.json]")
	}
	data, err := json.MarshalIndent(api.OpenAPI(), "", "  ")
	if err != nil {
		return fmt.Errorf("encode OpenAPI: %w", err)
	}
	data = append(data, '\n')
	if len(os.Args) == 2 {
		err = os.WriteFile(os.Args[1], data, 0644)
	} else {
		_, err = os.Stdout.Write(data)
	}
	if err != nil {
		return fmt.Errorf("write OpenAPI: %w", err)
	}
	return nil
}
