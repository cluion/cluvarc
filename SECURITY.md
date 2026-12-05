# Security policy

## Supported versions

Cluvarc is in public preview. Security fixes go into the latest v0.1.x release only.

## Reporting a vulnerability

Do not open a public issue, pull request or discussion for a vulnerability.

Report it privately through GitHub: on the [cluion/cluvarc](https://github.com/cluion/cluvarc) repository, open the **Security** tab and choose **Report a vulnerability**.
The report and the conversation about it stay private between you and the maintainers until a fix is published.

Please include:

- the Cluvarc and Go versions, and the platform;
- the package and function involved;
- the steps or the smallest program that shows the problem;
- what an attacker can do with it.

We will confirm the problem in the advisory, agree on a fix and a publication date with you, and credit you in the advisory unless you ask us not to.

## Scope

In scope: the packages in this repository, the `cluvarc` tool and the code it generates.
Out of scope: vulnerabilities in Go itself or in third-party modules, which go to their own maintainers; and applications built with Cluvarc, unless the framework causes the problem.
