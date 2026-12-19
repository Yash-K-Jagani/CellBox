class Cellbox < Formula
  desc "Local-first AI Agent Sandbox with hardened isolation, MCP server, and Studio UI"
  homepage "https://github.com/Yash-K-Jagani/CellBox"
  url "https://github.com/Yash-K-Jagani/CellBox/archive/refs/tags/v1.0.0.tar.gz"
  license "MIT"

  depends_on "go" => :build

  def install
    system "go", "build", *std_go_args(ldflags: "-s -w"), "./cmd/cellbox"
  end

  test do
    assert_match "cellbox", shell_output("#{bin}/cellbox version")
  end
end
