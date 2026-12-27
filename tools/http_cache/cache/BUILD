go_library(
    name = "cache",
    srcs = ["cache.go"],
    visibility = ["PUBLIC"],
    deps = [
        "//src/cli/logging",
        "//src/fs",
    ],
)

go_test(
    name = "cache_test",
    srcs = ["cache_test.go"],
    deps = [
        ":cache",
        "///third_party/go/github.com_stretchr_testify//assert",
        "///third_party/go/github.com_stretchr_testify//require",
    ],
)
