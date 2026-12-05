# Build and install from this checkout:  makepkg -si
pkgname=gam
pkgver=0.3.0
pkgrel=1
pkgdesc="TUI and CLI for all your GitHub, GitLab and Gitea/Codeberg accounts: branch sync status, cross-host fast-forwards, mirrors"
arch=('x86_64' 'aarch64')
license=('unknown')
depends=('git')
makedepends=('go')
optdepends=('gnome-keyring: store tokens (or any Secret Service provider)'
            'kwallet: store tokens on KDE'
            'xdg-utils: open the login page automatically')
options=('!debug')

build() {
  cd "$startdir"
  export CGO_ENABLED=0
  export GOFLAGS="-buildmode=pie -trimpath -mod=readonly -modcacherw"
  go build -ldflags "-X main.version=$pkgver" -o "$srcdir/gam" ./cmd/gam
}

check() {
  cd "$startdir"
  # not ./... — makepkg's own src/ and pkg/ dirs live here and pkg/ is unreadable
  go test ./cmd/... ./internal/...
}

package() {
  install -Dm755 "$srcdir/gam" "$pkgdir/usr/bin/gam"
  install -Dm644 "$startdir/README.md" "$pkgdir/usr/share/doc/gam/README.md"
  install -Dm644 "$startdir/DESIGN.md" "$pkgdir/usr/share/doc/gam/DESIGN.md"
}
