// apply_landlock restricts TCP connect() to the given comma-separated ports, and scopes
// abstract Unix sockets and signals to this sandbox. Requires Landlock ABI >= 6.
int apply_landlock(const char* ports);
