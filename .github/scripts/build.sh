#!/bin/bash

OUTPUT_DIR=$PWD/dist
mkdir -p ${OUTPUT_DIR}

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o ${OUTPUT_DIR}/go-utils -ldflags "-X github.com/rabobank/go-utils/conf.VERSION=${VERSION} -X github.com/rabobank/go-utils/conf.COMMIT=${COMMIT}" .
