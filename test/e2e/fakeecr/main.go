// fakeecr serves the fake ECR API for the end-to-end test. It reads its images from a JSON
// file, and a GET returns what it holds now.
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"

	"github.com/iasonS/ecr-keeper/internal/fakeecr"
)

func main() {
	text, err := os.ReadFile(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	fake := &fakeecr.Server{}
	if err := json.Unmarshal(text, &fake.Repositories); err != nil {
		log.Fatal(err)
	}

	log.Fatal(http.ListenAndServe(":8081", fake))
}
