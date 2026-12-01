// apply_landlock restricts TCP connect() to the given comma-separated ports. Requires Landlock
// ABI >= 4 (Linux 6.7). With ABI >= 6 (Linux 6.12) it also scopes abstract Unix sockets and
// signals to this sandbox; on older kernels those are silently left unrestricted.
int apply_landlock(const char* ports);
