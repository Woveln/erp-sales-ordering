#!/usr/bin/env bash
set -euo pipefail

destination=${1:?需要输出目录}
mkdir -p "$destination"
sed '/^\[package\]$/,/^\[/s/^version = .*/version = "0.0.0"/' Cargo.toml > "$destination/Cargo.toml"
sed '/^name = "sales-ordering"$/{n;s/^version = .*/version = "0.0.0"/;}' Cargo.lock > "$destination/Cargo.lock"
