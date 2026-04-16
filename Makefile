.PHONY: build install uninstall

BIN := bin/jlab

build:
	go build -o $(BIN) ./cmd/jlab

install: build
	ln -sf $(PWD)/$(BIN) /usr/local/bin/jlab
	@echo "Installed: /usr/local/bin/jlab → $(PWD)/$(BIN)"

uninstall:
	rm -f /usr/local/bin/jlab
	@echo "Removed /usr/local/bin/jlab"
