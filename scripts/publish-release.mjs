import { execFileSync } from "node:child_process";
import { appendFileSync } from "node:fs";
import semanticRelease from "semantic-release";

const output = process.env.GITHUB_OUTPUT;
if (!output) {
    throw new Error("GITHUB_OUTPUT is required");
}

const git = (...args) => execFileSync("git", args, { encoding: "utf8" }).trim();
const release = await semanticRelease();
const publishedTag = release?.nextRelease?.gitTag;
const stableTag = /^v(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)$/;

// A rerun can resume image publication for the exact commit already tagged.
const tag = publishedTag ?? git("tag", "--points-at", "HEAD", "--sort=-version:refname")
    .split("\n").find((candidate) => stableTag.test(candidate));

if (tag) {
    if (!stableTag.test(tag) || git("rev-parse", "refs/tags/" + tag + "^{commit}") !== git("rev-parse", "HEAD")) {
        throw new Error("Release tag does not identify the checked-out commit");
    }
    appendFileSync(output, `new_release_published=true\nnew_release_version=${tag.slice(1)}\n`);
} else {
    appendFileSync(output, "new_release_published=false\n");
}
