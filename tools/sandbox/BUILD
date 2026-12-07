subinclude("///cc//build_defs:c", "///cc//build_defs:cc")

c_library(
    name = "sandbox",
    srcs = [
        "landlock.c",
        "sandbox.c",
        "seccomp.c",
    ],
    hdrs = ["sandbox.h"],
    private_hdrs = [
        "landlock.h",
        "seccomp.h",
    ],
)

c_binary(
    name = "please_sandbox",
    srcs = ["main.c"],
    static = (CONFIG.get("STATIC_SANDBOX") is not None),
    visibility = ["PUBLIC"],
    deps = [":sandbox"],
)

cc_test(
    name = "sandbox_test",
    srcs = ["sandbox_test.cc"],
    deps = [
        ":sandbox",
    ],
)
