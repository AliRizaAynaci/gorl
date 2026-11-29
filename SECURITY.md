# Security Policy

## Supported Versions

Security fixes are released on the latest `v2.x` minor line:

| Version | Supported |
| --- | --- |
| `v2.x` (latest) | Yes |
| `< v2.0` | No |

## Reporting a Vulnerability

Please **do not** report security vulnerabilities through public GitHub issues or discussions.

Instead, report them privately using one of the following channels:

1. **GitHub Private Vulnerability Reporting** (preferred): Open a draft security advisory at
   <https://github.com/AliRizaAynaci/gorl/security/advisories/new>.
2. **Email**: Contact the maintainer at `aynacialiriza@gmail.com` with the subject `[SECURITY] GoRL: <short summary>`.

Please include:

- A clear description of the issue and potential impact (for example, rate-limit bypass, header spoofing, or DoS vector)
- Steps to reproduce or a minimal Go test case
- Affected version (`go list -m github.com/AliRizaAynaci/gorl/v2`) and configuration (algorithm, backend, middleware)

You can expect an initial acknowledgement within **72 hours**, followed by a coordinated fix and release timeline.
