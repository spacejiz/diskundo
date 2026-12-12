# diskundo

**되돌릴 수 없는 삭제 없이 macOS 디스크 공간을 확보하는 CLI 도구**

[English README](README.md)

diskundo는 지운 것을 **언제든 되돌릴 수 있게** 설계했고, 모든 경로를 실제로 건드리기 직전에 한 번 더 검사합니다.

## 명령어

| 명령 | 설명 |
|---|---|
| `diskundo scan` | `clean`이 지울 대상을 보여주기만 함 (아무것도 바꾸지 않음) |
| `diskundo clean` | 앱 캐시, 로그, Xcode DerivedData, npm/cargo/pip 캐시, 에디터·브라우저 코드 캐시 정리 |
| `diskundo purge [DIR…]` | `node_modules`, `target`, `.build`, `Pods`, `.gradle`, `.next` 등 다시 빌드할 수 있는 산출물 정리 |
| `diskundo uninstall 앱이름` | 앱과 `~/Library`에 남은 관련 파일을 함께 제거 (번들 ID나 이름이 정확히 일치하는 것만) |
| `diskundo restore` | 격리 세션 목록을 보여주고, 세션 전체나 특정 경로만 복원 |
| `diskundo empty` | 격리된 파일을 지금 영구 삭제해서 공간 확보 |
| `diskundo apply PLAN` | `--plan`으로 만든 계획 파일을 검토한 뒤 실행 |

## 무엇이 더 안전한가

- **격리 후 삭제**: 바로 `rm -rf` 하지 않고 같은 볼륨의 격리 폴더로 옮깁니다(즉시 끝나는 rename). 7일 뒤 또는 `diskundo empty`를 실행할 때 영구 삭제됩니다.
- **복원**: `diskundo restore --last`로 마지막 작업을 되돌립니다.
- **크래시에도 안전**: 파일을 옮기기 *전에* 저널에 먼저 기록합니다.
- **TOCTOU 방어**: 스캔할 때 device와 inode를 기록해 두고, 실행 직전에 다시 확인합니다. 그 사이에 다른 디렉터리나 심볼릭 링크로 바뀐 항목은 건너뜁니다.
- **대소문자 무시 경로 검사**: APFS는 기본적으로 대소문자를 구분하지 않으므로 `~/library/keychains`도 보호 대상으로 막습니다. 상위 경로에 심볼릭 링크가 있거나 마운트 포인트인 경우도 거부합니다.
- **절대 건드리지 않는 곳**: `~/.ssh`, 키체인, iCloud Drive, Mail, Messages, 사진 보관함, `~/Documents`·`~/Desktop` 등 개인 폴더(빌드 산출물 예외), `.git`
- **규칙은 데이터 파일로 관리**: [`builtin.json`](internal/rules/builtin.json) 하나만 보면 전부 리뷰할 수 있습니다. `~/*`, `..`, `**` 같은 패턴은 검증 단계에서 거부합니다.
- **위험도 구분**: `review` 등급(Go 모듈 캐시, Gradle 등)은 `--all`을 줘야만 목록에 나옵니다.
- **purge 오탐 방지**: `node_modules`는 옆에 `package.json`이 있을 때만 대상으로 삼습니다. git이 추적하는 디렉터리는 건너뛰고, 최근 7일 안에 바뀐 항목은 기본 선택에서 뺍니다. git을 실행할 때 `core.fsmonitor`를 꺼서 악성 저장소가 코드를 실행하지 못하게 막습니다.
- **sudo 불필요**: root로 실행하면 거부합니다.
- **외부 의존성 0개**: Go 표준 라이브러리만 사용합니다. 릴리스에는 빌드 출처 증명(attestation)이 붙습니다.
- **감사 로그**: `~/Library/Logs/diskundo/operations.log`에 남고, `diskundo log`로 볼 수 있습니다.

## 설치

```bash
go install github.com/spacejiz/diskundo/cmd/diskundo@latest
```

## 설정

`~/.config/diskundo/config.json` 파일로 설정합니다. 예시는 [README.md](README.md#configuration)를 참고하세요.

[Mole](https://github.com/tw93/Mole)에서 영감을 받았지만, 코드를 공유하지 않는 독립 구현입니다. 라이선스: MIT
