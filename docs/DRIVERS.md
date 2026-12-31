# CellBox Driver Comparison Matrix

| Driver | Flag | Isolation | Zero-Docker | GPU / MIG | Best For |
| --- | --- | --- | --- | --- | --- |
| Docker | `--driver docker` | OCI container + read-only rootfs + `cap-drop=ALL` | No | Yes (`DeviceRequests`) | Production coding & ML agents |
| Podman / containerd | `--driver podman` / `containerd` | Rootless OCI container | Yes | Optional | Rootless Linux hosts |
| Kubernetes | `--driver k8s` | Hardened Pod + NetworkPolicy | Yes | Optional | Multi-node cluster fleets |
| OSBox | `--driver os` | Windows Job Objects / Linux namespaces + cgroups v2 | Yes | No | Fast local isolation without Docker |
| Wasm / WASI | `--driver wasm` | WebAssembly sandbox + built-in binary validator | Yes | No | Ultra-lightweight untrusted plugins |
| Firecracker | (Go driver) | Linux KVM microVM + jailer + vsock | Yes | No | Strongest VM-level multi-tenant isolation |
| Local | `--driver local` | Temp workspace + cached `absRoot` + hardlink CoW | Yes | No | CI, unit tests, rapid dev |
