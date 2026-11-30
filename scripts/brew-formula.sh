#!/bin/sh
# 按发布压缩包的校验和生成 Homebrew 公式,输出到标准输出。由 make release 调用。
# 用法:scripts/brew-formula.sh <版本> <checksums.txt>
set -eu

version=$1
sums=$2
base="https://github.com/ZeroZ-lab/bugu/releases/download/v$version"

# block <系统> <架构>:一个平台的 url 和 sha256。
block() {
	file="bugu-$version-$1-$2.tar.gz"
	sum=$(awk -v f="$file" '$2 == f { print $1 }' "$sums")
	if [ -z "$sum" ]; then
		echo "brew-formula: $sums 里没有 $file" >&2
		exit 1
	fi
	printf '      url "%s/%s"\n      sha256 "%s"\n' "$base" "$file" "$sum"
}

darwin_arm64=$(block darwin arm64)
darwin_amd64=$(block darwin amd64)
linux_arm64=$(block linux arm64)
linux_amd64=$(block linux amd64)

cat <<EOF
class Bugu < Formula
  desc "Run scripts and AI command-line tools on a schedule"
  homepage "https://github.com/ZeroZ-lab/bugu"
  version "$version"
  license "MIT"

  on_macos do
    on_arm do
$darwin_arm64
    end
    on_intel do
$darwin_amd64
    end
  end

  on_linux do
    on_arm do
$linux_arm64
    end
    on_intel do
$linux_amd64
    end
  end

  def install
    bin.install "bugu"
  end

  def caveats
    <<~EOS
      Install the daemon as a background service (launchd on macOS, a systemd user service on Linux):
        bugu daemon install
      On a Linux server, keep it running without a login session:
        loginctl enable-linger \$USER
      This build has no desktop app. On a Mac, the app is attached to each GitHub release.
    EOS
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/bugu version")
  end
end
EOF
