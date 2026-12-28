go_library(
    name = "generate",
    srcs = ["generate.go"],
    pgo_file = "//:pgo",
    visibility = ["//src/..."],
    deps = [
        "//src/cli/logging",
        "//src/core",
        "//src/fs",
        "//src/scm",
    ],
)

go_test(
    name = "generate_test",
    srcs = ["generate_test.go"],
    deps = [
        ":generate",
        "///third_party/go/github.com_stretchr_testify//assert",
        "///third_party/go/github.com_stretchr_testify//require",
        "//src/core",
    ],
)
