#!/usr/bin/env python3
"""Offline source/security checks for hosts without an Android toolchain."""

from __future__ import annotations

import re
import sys
import tomllib
import xml.etree.ElementTree as ET
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
MAIN = ROOT / "app/src/main"
ANDROID = "{http://schemas.android.com/apk/res/android}"


def require(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def check_balanced(path: Path) -> None:
    text = path.read_text(encoding="utf-8")
    stack: list[tuple[str, int]] = []
    pairs = {"}": "{", ")": "(", "]": "["}
    i = 0
    line = 1
    while i < len(text):
        if text.startswith("//", i):
            newline = text.find("\n", i)
            i = len(text) if newline < 0 else newline
            continue
        if text.startswith("/*", i):
            end = text.find("*/", i + 2)
            require(end >= 0, f"{path}: unterminated block comment")
            line += text[i:end].count("\n")
            i = end + 2
            continue
        if text.startswith('\"\"\"', i):
            end = text.find('\"\"\"', i + 3)
            require(end >= 0, f"{path}: unterminated raw string")
            line += text[i:end].count("\n")
            i = end + 3
            continue
        char = text[i]
        if char in {'\"', "'"}:
            quote = char
            i += 1
            while i < len(text):
                if text[i] == "\\":
                    i += 2
                    continue
                if text[i] == quote:
                    i += 1
                    break
                i += 1
            else:
                raise AssertionError(f"{path}:{line}: unterminated string")
            continue
        if char == "\n":
            line += 1
        elif char in "({[":
            stack.append((char, line))
        elif char in ")}]":
            require(bool(stack), f"{path}:{line}: unexpected {char}")
            opening, opening_line = stack.pop()
            require(pairs[char] == opening, f"{path}:{line}: mismatched {char} (opened line {opening_line})")
        i += 1
    if stack:
        raise AssertionError(f"{path}: unclosed delimiter at line {stack[-1][1]}")


def check_manifest() -> None:
    manifest_path = MAIN / "AndroidManifest.xml"
    manifest = ET.parse(manifest_path).getroot()
    require(manifest.tag == "manifest", "AndroidManifest root must be manifest")
    application = manifest.find("application")
    require(application is not None, "Manifest must declare application")
    require(application.get(ANDROID + "usesCleartextTraffic") == "false", "Cleartext must be disabled")
    require(application.get(ANDROID + "allowBackup") == "false", "Session backup must be disabled")
    require(application.get(ANDROID + "networkSecurityConfig") == "@xml/network_security_config", "Missing network security config")
    permissions = {
        item.get(ANDROID + "name")
        for item in manifest.findall("uses-permission")
    }
    require(permissions == {"android.permission.INTERNET"}, f"Unexpected permissions: {permissions}")

    network = ET.parse(MAIN / "res/xml/network_security_config.xml").getroot()
    require(network.find("base-config").get("cleartextTrafficPermitted") == "false", "Network base config permits cleartext")

    activity = application.find("activity")
    require(activity is not None and activity.get(ANDROID + "exported") == "true", "Launcher activity must be exported")
    require(activity.find("intent-filter/action").get(ANDROID + "name") == "android.intent.action.MAIN", "Missing MAIN action")


def check_security_sources() -> None:
    sources = list(MAIN.rglob("*.kt")) + [MAIN / "AndroidManifest.xml"]
    forbidden = re.compile(r"WebView|android\.webkit|loadUrl|evaluateJavascript|addJavascriptInterface|Capacitor", re.I)
    secrets = re.compile(
        r"AKIA[0-9A-Z]{16}|ghp_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]+|"
        r"sk_live_[A-Za-z0-9]+|AIza[0-9A-Za-z_-]{30,}|-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----"
    )
    for path in sources:
        text = path.read_text(encoding="utf-8")
        require(not forbidden.search(text), f"{path}: forbidden web-shell API")
        require(not secrets.search(text), f"{path}: possible embedded credential")
        scannable = text.replace("http://schemas.android.com/apk/res/android", "")
        require("http://" not in scannable, f"{path}: cleartext URL")
        require("api.bcgame" not in text.lower(), f"{path}: possible production endpoint")

    client = (MAIN / "kotlin/dev/bcgame/core/ApiClient.kt").read_text(encoding="utf-8")
    require('uri.scheme.equals("https"' in client, "API configuration must enforce HTTPS")
    require("rawUserInfo == null" in client, "API URLs must reject embedded credentials")
    require("Idempotency-Key" in (MAIN / "kotlin/dev/bcgame/core/Idempotency.kt").read_text(encoding="utf-8"), "Missing idempotency header")
    require(not re.search(r"\.retry\s*\(|HttpRequestRetry|install\s*\(\s*Retry", client), "Implicit mutation retries are forbidden")
    require("catch (cancelled: CancellationException)" in client, "Coroutine cancellation must be preserved")

    mutations = re.findall(r"method = HttpMethod\.(POST|PUT|PATCH|DELETE),\s*body = .*?operationId = \"([^\"]+)\"", client, re.S)
    require(mutations, "No typed mutation calls found")
    exempt = {"login", "refreshSession", "logout"}
    for _, operation in mutations:
        require(operation in exempt, f"Mutation {operation} needs a caller-owned idempotency key argument")


def check_navigation_and_touch_targets() -> None:
    navigation = (MAIN / "kotlin/dev/bcgame/ui/AppRoot.kt").read_text(encoding="utf-8")
    screens = (MAIN / "kotlin/dev/bcgame/ui/PlaceholderScreens.kt").read_text(encoding="utf-8")
    theme = (MAIN / "kotlin/dev/bcgame/ui/theme/Theme.kt").read_text(encoding="utf-8")
    for route in ("LoginRoute", "LobbyRoute", "WalletRoute", "RecordsRoute", "GameDetailRoute"):
        require(f"composable<{route}>" in navigation, f"Missing navigation destination {route}")
    require("navController.navigate(GameDetailRoute(gameId))" in navigation, "Game detail is not reachable")
    require("val MinTouchTarget = 48.dp" in theme, "Minimum accessible touch target must be 48dp")
    require("heightIn(min = Spacing.MinTouchTarget)" in screens, "Primary action lacks minimum touch target")
    require("heightIn(min = 72.dp)" in screens, "Game cards lack accessible touch target")


def check_build_files() -> None:
    for name in ("settings.gradle.kts", "build.gradle.kts", "app/build.gradle.kts"):
        require((ROOT / name).is_file(), f"Missing {name}")
    catalog = tomllib.loads((ROOT / "gradle/libs.versions.toml").read_text(encoding="utf-8"))
    require(catalog["plugins"]["kotlin-compose"]["id"] == "org.jetbrains.kotlin.plugin.compose", "Compose compiler plugin missing")
    require(catalog["plugins"]["kotlin-serialization"]["id"] == "org.jetbrains.kotlin.plugin.serialization", "Serialization plugin missing")
    dependencies = " ".join(f"{key}={value}" for key, value in catalog["libraries"].items())
    require("ktor-client-okhttp" in dependencies and "ktor-client-core" in dependencies, "Native Ktor transport missing")
    require("navigation-compose" in dependencies, "Navigation Compose missing")
    gradle = (ROOT / "app/build.gradle.kts").read_text(encoding="utf-8")
    require("minSdk = 26" in gradle and "targetSdk = 35" in gradle, "Unexpected Android SDK levels")
    require('buildConfigField("String", "API_BASE_URL", "\\"\\"")' in gradle, "API base URL must default to unconfigured")
    properties = (ROOT / "gradle.properties").read_text(encoding="utf-8")
    require("org.gradle.java.installations.auto-download=false" in properties, "Silent JDK downloads must be disabled")


def check_tests() -> None:
    tests = list((ROOT / "app/src/test").rglob("*.kt"))
    require(tests, "JUnit contract tests missing")
    text = "\n".join(path.read_text(encoding="utf-8") for path in tests)
    for behavior in (
        "safe integer boundary",
        "currency scales",
        "monotonic elapsed time",
        "RFC3339",
        "idempotency exception",
        "flat Go errors",
        "legacy nested errors",
        "malformed success",
        "lobby queries",
        "transport failures",
    ):
        require(behavior in text, f"Missing contract coverage: {behavior}")
    require(text.count("@Test") >= 20, "Expected at least 20 contract tests")


def main() -> int:
    kotlin_files = sorted(set((ROOT).rglob("*.kt")) | set((ROOT).rglob("*.kts")))
    for path in kotlin_files:
        check_balanced(path)
    for path in MAIN.rglob("*.xml"):
        ET.parse(path)
    check_manifest()
    check_security_sources()
    check_navigation_and_touch_targets()
    check_build_files()
    check_tests()
    print(
        f"Static verification passed: {len(kotlin_files)} Kotlin files balanced; "
        "XML/TOML valid; manifest security, native-only stack, navigation, touch targets, "
        "and contract test coverage checked."
    )
    print("NOTE: This is not a Kotlin compile, Gradle test, APK build, or device run.")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (AssertionError, ET.ParseError, tomllib.TOMLDecodeError) as error:
        print(f"STATIC CHECK FAILED: {error}", file=sys.stderr)
        sys.exit(1)
