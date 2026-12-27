import type { SidebarsConfig } from "@docusaurus/plugin-content-docs";

const sidebars: SidebarsConfig = {
  tutorialSidebar: [
    "intro",
    "history",
    "usage",
    "benchmarks",
    "playground",
    {
      type: "category",
      label: "Language",
      items: [
        "lang/syntax",
        "lang/annotation-scope",
        "lang/code-style",
        "lang/return-value-patterns",
        "lang/str",
        "lang/symbol",
        "lang/export",
        "lang/memory",
        "lang/module",
        "lang/host-interop",
      ],
    },
    {
      type: "category",
      label: "JS Backend",
      items: ["lang/js-backend"],
    },
    {
      type: "category",
      label: "Standard Library",
      items: [
        "std/overview",
        "std/basic-types",
        "std/core-library",
        "std/os-and-files",
        "std/time-and-date",
        "std/logging",
        "std/data-structures",
        "std/database",
        "std/encoding",
        "std/archives",
        "std/crypto",
        "std/data-exchange",
        "std/async",
        "std/sync",
        "std/atomic",
        "std/global",
        "std/others",
        "std/module-overview",
      ],
    },
  ],
};

export default sidebars;
