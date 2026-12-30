#!/usr/bin/env bash
# Run from the Luminyra workspace root. Resolve public products as a separate application.
set -euo pipefail
root=$PWD
dest=$(mktemp -d)
trap 'rm -rf "$dest"' EXIT
clients=(Ward Pier Lark Till Mast Bell Murmur Crate Berth Atoll Beacon Coffer Weir)
cd "$dest"
case "${1:-}" in
swift)
  cat > Package.swift <<'SWIFT'
// swift-tools-version: 6.2
import PackageDescription
import Foundation

let root = ProcessInfo.processInfo.environment["LUMINYRA_ROOT"]!
let names = ProcessInfo.processInfo.environment["LUMINYRA_CLIENTS"]!.split(separator: " ").map(String.init)
let package = Package(
    name: "Consumer",
    platforms: [.macOS(.v13), .iOS(.v16)],
    dependencies: names.map { .package(path: root + "/" + $0.lowercased() + "/sdk/swift") },
    targets: [.executableTarget(name: "Consumer", dependencies: names.map {
        .product(name: "Luminyra" + $0, package: $0.lowercased())
    })]
)
SWIFT
  mkdir -p Sources/Consumer
  for name in "${clients[@]}"; do
    printf 'import Luminyra%s\n_ = %sClient.self\n' "$name" "$name"
  done > Sources/Consumer/main.swift
  LUMINYRA_ROOT="$root" LUMINYRA_CLIENTS="${clients[*]}" swift run -j 4 Consumer
  ;;
android)
  cat > settings.gradle.kts <<'KOTLIN'
pluginManagement { repositories { google(); mavenCentral(); gradlePluginPortal() } }
dependencyResolutionManagement { repositories { google(); mavenCentral() } }
rootProject.name = "consumer"
val root = System.getenv("LUMINYRA_ROOT")
KOTLIN
  cat > build.gradle.kts <<'KOTLIN'
plugins {
    id("com.android.application") version "9.5.3"
    kotlin("jvm") version "2.5.0" apply false
}
android {
    namespace = "dev.luminyra.consumer"
    compileSdk { version = release(37) { minorApiLevel = 1 } }
    defaultConfig { minSdk = 28 }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
}
dependencies {
    implementation("dev.luminyra.parley:voice:local")
KOTLIN
  echo 'includeBuild("$root/parley/sdk/kotlin") { name = "parley" }' >> settings.gradle.kts
  mkdir -p src/main/kotlin
  echo '<manifest xmlns:android="http://schemas.android.com/apk/res/android"><application/></manifest>' > src/main/AndroidManifest.xml
  echo 'package dev.luminyra.consumer' > src/main/kotlin/Consumer.kt
  echo 'val emptyPlan = dev.luminyra.parley.voice.planMeetingSubscriptions(emptyList(), "me", emptySet())' >> src/main/kotlin/Consumer.kt
  for name in "${clients[@]}"; do
    service=$(echo "$name" | tr '[:upper:]' '[:lower:]')
    printf 'includeBuild("$root/%s/sdk/kotlin") { name = "luminyra-%s" }\n' "$service" "$service" >> settings.gradle.kts
    printf '    implementation("dev.luminyra:luminyra-%s:local")\n' "$service" >> build.gradle.kts
    printf 'val %s = dev.luminyra.%s.%sClient::class\n' "$service" "$service" "$name" >> src/main/kotlin/Consumer.kt
  done
  echo '}' >> build.gradle.kts
  printf 'android.useAndroidX=true\norg.gradle.jvmargs=-Xmx3g -XX:MaxMetaspaceSize=1g\norg.gradle.daemon.idletimeout=300000\n' > gradle.properties
  LUMINYRA_ROOT="$root" gradle --max-workers=4 assembleDebug
  ;;
*) echo "Choose swift or android" >&2; exit 2 ;;
esac
