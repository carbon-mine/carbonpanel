package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/athNdev/carbon-panel/cmd/geyser/pin"
)

const (
	geyserJar  = "/opt/geyser/Geyser.jar"
	dataDir    = "/data"
	configFile = "/data/config.yml"

	// defaultBedrockAddress keeps a standalone Geyser entrypoint off the
	// network. Setting BEDROCK_ADDRESS explicitly is the opt-in to a wider
	// bind; the shipped module template does that for its UDP proxy.
	defaultBedrockAddress = "127.0.0.1"
)

func main() {
	puid := getEnvInt("PUID", 1000)
	pgid := getEnvInt("PGID", 1000)

	// Ensure data directory exists and is owned correctly
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		fatal("failed to create data dir: %v", err)
	}
	if err := chownPath(dataDir, puid, pgid); err != nil {
		fatal("failed to chown data dir: %v", err)
	}

	// Download the pinned Geyser jar if the image did not bake one in.
	if _, err := os.Stat(geyserJar); os.IsNotExist(err) {
		fmt.Println("Downloading pinned Geyser standalone...")
		if err := downloadGeyser(geyserJar); err != nil {
			fatal("failed to download geyser: %v", err)
		}
	}

	if err := pin.InstallFloodgate(getEnv("JAVA_PLUGINS_DIR", ""), http.DefaultClient); err != nil {
		fatal("failed to install floodgate: %v", err)
	}

	// Generate config if needed
	if getEnv("OVERWRITE_CONFIG", "false") == "true" || !fileExists(configFile) {
		if err := generateConfig(configFile); err != nil {
			fatal("failed to generate config: %v", err)
		}
		if err := chownPath(configFile, puid, pgid); err != nil {
			fatal("failed to chown config: %v", err)
		}
	}

	// Chown data directory recursively
	if err := chownRecursive(dataDir, puid, pgid); err != nil {
		fatal("failed to chown data dir: %v", err)
	}

	// Build java command
	javaOpts := getEnv("JAVA_OPTS", "-Dlog4j2.disableJmx=true")
	initMem := getEnv("INIT_MEMORY", "1024M")
	maxMem := getEnv("MAX_MEMORY", "1024M")

	args := []string{
		"java",
		javaOpts,
		"-Xms" + initMem,
		"-Xmx" + maxMem,
		"-jar", geyserJar,
	}

	// Find java binary
	javaPath, err := exec.LookPath("java")
	if err != nil {
		fatal("java not found: %v", err)
	}

	// Change to data directory
	if err := os.Chdir(dataDir); err != nil {
		fatal("failed to chdir: %v", err)
	}

	if err := runJava(javaPath, args, puid, pgid); err != nil {
		fatal("failed to exec java: %v", err)
	}
}

func downloadGeyser(dest string) error {
	return pin.Fetch(http.DefaultClient, pin.URL, dest, pin.SHA256, pin.MaxBytes)
}

func generateConfig(path string) error {
	auth, err := pin.RemoteAuthType(os.Getenv("REMOTE_AUTH_TYPE"), os.Getenv("GEYSER_ALLOW_OFFLINE_AUTH"))
	if err != nil {
		return err
	}
	bedrockAddress := resolveBedrockAddress()
	if bedrockBindIsPublic(bedrockAddress) {
		fmt.Fprintf(os.Stderr, "warning: BEDROCK_ADDRESS=%q listens on all interfaces; restrict the published UDP port to trusted networks\n", bedrockAddress)
	}
	config := fmt.Sprintf(`bedrock:
  address: %s
  port: %s
  motd1: "%s"
  motd2: "%s"
  server-name: "%s"
  enable-proxy-protocol: %s

remote:
  address: %s
  port: %s
  auth-type: %s
  allow-password-authentication: %s
  use-proxy-protocol: %s
  forward-hostname: %s

floodgate-key-file: %s
command-suggestions: %s
passthrough-motd: %s
passthrough-protocol-name: %s
passthrough-player-counts: %s
legacy-ping-passthrough: %s
ping-passthrough-interval: %s
max-players: %s
debug-mode: %s
general-thread-pool: %s
allow-third-party-capes: %s
allow-third-party-ears: %s
show-cooldown: %s
show-coordinates: %s
emote-offhand-workaround: %s
default-locale: %s
cache-images: %s
allow-custom-skulls: %s
add-non-bedrock-items: %s
above-bedrock-nether-building: %s
force-resource-packs: %s
xbox-achievements-enabled: %s

metrics:
  enabled: %s
  uuid: %s
`,
		bedrockAddress,
		getEnv("BEDROCK_PORT", "19132"),
		getEnv("BEDROCK_MOTD1", "GeyserMC"),
		getEnv("BEDROCK_MOTD2", "Minecraft Server"),
		getEnv("BEDROCK_SERVERNAME", "Geyser"),
		getEnv("BEDROCK_ENABLE_PROXY_PROTOCOL", "false"),
		getEnv("REMOTE_ADDRESS", "auto"),
		getEnv("REMOTE_PORT", "25565"),
		auth,
		getEnv("REMOTE_ALLOW_PASS_AUTH", "true"),
		getEnv("REMOTE_USE_PROXY_PROTOCOL", "false"),
		getEnv("REMOTE_FORWARD_HOSTNAME", "false"),
		getEnv("GEYSER_FLOODGATE_KEY_FILE", "key.pem"),
		getEnv("GEYSER_COMMAND_SUGGESTIONS", "true"),
		getEnv("GEYSER_PASSTHROUGH_MOTD", "false"),
		getEnv("GEYSER_PASSTHROUGH_PROTOCOL_NAME", "false"),
		getEnv("GEYSER_PASSTHROUGH_PLAYER_COUNTS", "false"),
		getEnv("GEYSER_PASSTHROUGH_LEGACY_PING", "false"),
		getEnv("GEYSER_PASSTHROUGH_INTERVAL", "3"),
		getEnv("GEYSER_MAX_PLAYER", "100"),
		getEnv("GEYSER_DEBUG", "false"),
		getEnv("GEYSER_GENERAL_THREAD_POOL", "32"),
		getEnv("GEYSER_ALLOW_THIRD_PARTY_CAPES", "true"),
		getEnv("GEYSER_ALLOW_THIRD_PARTY_EARS", "false"),
		getEnv("GEYSER_SHOW_COOLDOWN", "title"),
		getEnv("GEYSER_SHOW_COORDINATES", "true"),
		getEnv("GEYSER_EMOTE_OFFHAND_WORKAROUND", "disabled"),
		getEnv("GEYSER_DEFAULT_LOCALE", "en_us"),
		getEnv("GEYSER_CACHE_IMAGES", "0"),
		getEnv("GEYSER_ALLOW_CUSTOM_SKULLS", "true"),
		getEnv("GEYSER_ADD_NON_BEDROCK_ITEMS", "true"),
		getEnv("GEYSER_ABOVE_BEDROCK_NETHER_BUILDING", "false"),
		getEnv("GEYSER_FORCE_RESOURCE_PACKS", "true"),
		getEnv("GEYSER_XBOX_ACHIEVEMENTS_ENABLED", "false"),
		getEnv("GEYSER_METRICS_ENABLED", "false"),
		getEnv("GEYSER_METRICS_UUID", "generateduuid"),
	)

	return os.WriteFile(path, []byte(config), 0644)
}

// resolveBedrockAddress defaults a standalone Geyser listener to loopback.
// Setting BEDROCK_ADDRESS explicitly is the opt-in to a wider bind: existing
// module instances and direct-entrypoint deployments that set it keep working.
func resolveBedrockAddress() string {
	return getEnv("BEDROCK_ADDRESS", defaultBedrockAddress)
}

// bedrockBindIsPublic reports wildcard binds, which expose the UDP listener on
// every container interface. Private and loopback addresses are not reported.
func bedrockBindIsPublic(address string) bool {
	addr := strings.TrimSpace(strings.Trim(address, "[]"))
	if addr == "*" {
		return true
	}
	if ip := net.ParseIP(addr); ip != nil {
		return ip.IsUnspecified()
	}
	return false
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getEnvInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if i, err := strconv.Atoi(v); err == nil {
			return i
		}
	}
	return def
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
// Disposable module-scope qualification fixture.
