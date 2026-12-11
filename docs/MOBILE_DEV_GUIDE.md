# SandyPay Mobile: From Zero to a Tested App

This guide is the full record of how the SandyPay wallet app was built, run in an Android emulator, tested and debugged. Every command here was actually run on this machine (Ubuntu, Node 24, Java 21). It assumes you know **TypeScript and React** but have never done mobile development.

Read it top to bottom once. After that, use [section 12, the cheat sheet](#12-cheat-sheet).

---

## 1. The mental model: React web vs React Native

React Native is still React: components, props, state, hooks and TypeScript all work the same. The difference is what your components turn into.

| Web React | React Native |
|---|---|
| `<div>` | `<View>` |
| `<p>`, `<span>` | `<Text>`. **All text must be inside `<Text>`**, or the app crashes |
| `<input>` | `<TextInput>` |
| `<button onClick>` | `<Pressable onPress>` |
| CSS files, `className` | `StyleSheet` objects, or `className` via NativeWind (we use this) |
| Browser runs your JS | The phone runs your JS in its own JS engine (Hermes) and draws **real native views** |
| Vite/webpack bundles code | **Metro** bundles code |
| React Router | **Expo Router** (file-based, like Next.js) |
| `localhost` is your machine | On the Android emulator, `localhost` is **the emulator itself**. Your machine is `10.0.2.2` |

```mermaid
flowchart LR
    TS["Your .tsx files"] --> Metro["Metro bundler<br/>(on your laptop)"]
    Metro -->|"JS bundle over Wi-Fi/USB"| Go["Expo Go app<br/>(on phone/emulator)"]
    Go --> Native["Real Android views"]
    Go -->|"fetch()"| API["SandyPay Go API<br/>(on your laptop)"]
```

### The tools, in one line each

- **Expo**: a framework on top of React Native that handles the native setup (camera, deep links, builds). We used it instead of the bare React Native CLI because SandyPay needs only standard features.
- **Expo Go**: a ready-made app installed on the phone/emulator. It downloads your JS from Metro and runs it, so **you never compile Android code** during development.
- **Metro**: the bundler. `npx expo start` starts it. It watches your files and pushes changes instantly (Fast Refresh).
- **Expo Router**: files in `app/` become screens. `app/index.tsx` is `/`, `app/pay.tsx` is `/pay`.
- **NativeWind**: lets you write Tailwind classes (`className="flex-1 p-5"`) in React Native.
- **React Native Reusables (RNR)**: the shadcn/ui equivalent for React Native. Components are copied into your project, not installed as a library.
- **Android SDK / emulator / adb**: Google's tools. The emulator is a virtual phone, and `adb` (Android Debug Bridge) is the command line for controlling it.

### Expo Go vs a "development build"

| | Expo Go (what we used) | Development build |
|---|---|---|
| Setup | None, it's an app from Expo | You compile your own app once (`npx expo run:android`) |
| Custom native code | Only what Expo Go ships with | Anything |
| Your URL scheme (`sandypay://`) | **Does not work**. Expo Go uses `exp://` | Works |
| When to switch | When you need a native library Expo Go lacks, or real deep links | |

---

## 2. Prerequisites

Check what you have:

```bash
node --version      # v24.13.0 here; Expo needs Node 20+
npm --version
java -version       # Java 17+ needed by Android's sdkmanager (21 here)
ls -l /dev/kvm      # must exist for a fast emulator
groups              # must include "kvm"
free -g             # emulator + Metro want ~4 GB free
```

If `/dev/kvm` is missing, enable virtualization (VT-x/AMD-V) in BIOS. If you're not in the `kvm` group:

```bash
sudo usermod -aG kvm $USER   # then log out and back in
```

Without KVM the emulator still runs, but very slowly.

---

## 3. Creating the Expo app

All commands run from `~/projects/sandypay`.

### 3.1 Scaffold

```bash
npx --yes create-expo-app@latest mobile --template blank-typescript
cd mobile
```

This created an Expo SDK 58 project with React 19 and React Native 0.88.

### 3.2 Install native-capable libraries with `npx expo install`

```bash
npx expo install expo-router expo-camera expo-linking expo-constants expo-status-bar \
  react-native-safe-area-context react-native-screens react-native-reanimated
```

> **Rule:** for anything with native code, use `npx expo install <pkg>`, not `npm install`. Expo picks the version that matches your SDK. A mismatched native library is the most common cause of mysterious crashes.

What each one does:

| Package | Purpose |
|---|---|
| `expo-router` | File-based navigation |
| `expo-camera` | Camera + QR scanning |
| `expo-linking` | Opening/receiving URLs (deep links) |
| `expo-status-bar` | Controls the phone's top status bar |
| `react-native-safe-area-context` | Keeps content out of the notch/home-bar areas |
| `react-native-screens` | Native screen containers used by the router |
| `react-native-reanimated` | Animation engine (NativeWind needs it) |

### 3.3 Styling: NativeWind (debugging story #1)

The first attempt failed:

```text
npm error ERESOLVE could not resolve
npm error peer react@"^19.3.1" from react-dom@19.3.1
npm error Found: react@19.3.0
```

**What it means:** npm's strict peer-dependency check found that an Expo Router dependency wants `react-dom` 19.3.1, which wants React 19.3.1, while Expo pins React 19.3.0. They work together fine; npm is just being strict.

**Fix:** tell npm to use the older, relaxed peer rules for this project only:

```bash
printf 'legacy-peer-deps=true\n' > .npmrc
npm install --save-exact nativewind@4.2.7
npm install --save-dev tailwindcss@^3.4.17 babel-preset-expo prettier-plugin-tailwindcss
```

NativeWind 4.2.7 is the stable version (v5 was a release candidate). v4 uses **Tailwind CSS 3**, not 4.

### 3.4 NativeWind config files

NativeWind needs five small files. Each one's purpose:

**`babel.config.js`**: makes `className` work on React Native components.

```js
module.exports = function (api) {
  api.cache(true);
  return {
    presets: [
      ['babel-preset-expo', { jsxImportSource: 'nativewind' }],
      'nativewind/babel',
    ],
  };
};
```

**`metro.config.js`**: makes Metro compile Tailwind.

```js
const { getDefaultConfig } = require('expo/metro-config');
const { withNativeWind } = require('nativewind/metro');
const config = getDefaultConfig(__dirname);
module.exports = withNativeWind(config, { input: './global.css' });
```

**`tailwind.config.js`**: tells Tailwind which files use classes.

```js
module.exports = {
  content: ['./app/**/*.{js,jsx,ts,tsx}', './components/**/*.{js,jsx,ts,tsx}'],
  presets: [require('nativewind/preset')],
  theme: { extend: {} },
  plugins: [],
};
```

**`global.css`**: the Tailwind entry, imported once in `app/_layout.tsx`.

```css
@tailwind base;
@tailwind components;
@tailwind utilities;
```

**`nativewind-env.d.ts`**: TypeScript types for `className`, plus permission to import `.css`.

```ts
/// <reference types="nativewind/types" />
declare module '*.css';
```

### 3.5 App config

In **`package.json`**, point the entry at Expo Router instead of `index.ts`:

```json
"main": "expo-router/entry",
```

Then delete the template's entry files: `rm App.tsx index.ts`.

In **`app.json`**:

```json
"name": "SandyPay",
"slug": "sandypay",
"scheme": "sandypay",
"userInterfaceStyle": "automatic",
"ios": { "bundleIdentifier": "com.sandypay.wallet" },
"android": { "package": "com.sandypay.wallet" },
"plugins": [
  "expo-router",
  "expo-status-bar",
  ["expo-camera", { "cameraPermission": "Allow SandyPay to scan payment QR codes." }]
]
```

- `scheme` registers `sandypay://` links (in a development build; see section 1).
- `package`/`bundleIdentifier` is the app's unique ID in app stores.
- The `expo-camera` plugin sets the text of the camera permission prompt.

In **`tsconfig.json`**, add the `@/` import alias. `baseUrl` is intentionally absent; see debugging story #3.

```json
{
  "extends": "expo/tsconfig.base",
  "compilerOptions": { "strict": true, "paths": { "@/*": ["./*"] } },
  "exclude": ["lib/*.check.ts", "node_modules"]
}
```

### 3.6 UI components: shadcn-style (debugging story #2)

The intended command was:

```bash
npx @react-native-reusables/cli@latest add -y --styling-library nativewind button card input text badge label separator
```

**It hung** with no output for many minutes. Instead of waiting, we used RNR's own model (copy components into your project) and wrote the small set we needed by hand:

```bash
npm install class-variance-authority clsx tailwind-merge
```

- `lib/utils.ts`: `cn()`, which merges Tailwind classes (identical to shadcn's).
- `components/ui/button.tsx`: variants (`default`, `secondary`, `outline`, `ghost`, `destructive`) using `cva`, the same pattern as shadcn's Button.
- `components/ui/card.tsx`: `Card`, `CardHeader`, `CardTitle`, `CardDescription`, `CardContent`, `CardFooter`.
- `components/ui/input.tsx`: `Input`, `Label`, `Badge`.
- `components/ui/text.tsx`: `Text`.

If the CLI works for you later, `npx @react-native-reusables/cli@latest add button` drops in the official versions with the same import paths.

---

## 4. Project structure

```text
mobile/
  app/                    # Expo Router: every file is a screen
    _layout.tsx           # root: imports global.css, Stack navigator, deep-link listener
    index.tsx             # "/": home (pay a merchant, bank balance, test instruments)
    scan.tsx              # "/scan": camera QR scanner
    pay.tsx               # "/pay?session=cs_…": confirm and pay
  components/ui/          # shadcn-style components (yours to edit)
  lib/
    checkout.ts           # API calls: getCheckout, payCheckout, getBalance
    session.ts            # pure helpers: parseSessionId, formatAmount (no React Native imports)
    session.check.ts      # assert-based tests for session.ts
    utils.ts              # cn()
  app.json, babel.config.js, metro.config.js, tailwind.config.js, global.css, tsconfig.json
```

### How a screen reads params (like Next.js)

```tsx
// app/pay.tsx: opened by router.push({ pathname: '/pay', params: { session } })
const { session } = useLocalSearchParams<{ session: string }>();
```

### How the app finds the backend

```ts
// lib/checkout.ts
const fallback = Platform.select({ android: 'http://10.0.2.2:8080', default: 'http://127.0.0.1:8080' });
export const API_URL = process.env.EXPO_PUBLIC_SANDYPAY_API_URL ?? fallback;
```

- Only env vars starting with `EXPO_PUBLIC_` reach app code, and they're baked in at bundle time.
- **Never put secrets in them.** Anything in the app can be extracted. That's why the wallet calls only public endpoints, and the merchant API key stays on merchant servers.
- Emulator → your laptop: `10.0.2.2`. A physical phone → your laptop: your LAN IP (e.g. `192.168.0.119`), with the API listening on `0.0.0.0`.

---

## 5. Installing the Android SDK and emulator (no Android Studio)

Android Studio is a ~1.6 GB IDE. We only needed its command-line tools.

### 5.1 Download command-line tools

```bash
mkdir -p ~/Android/Sdk/cmdline-tools
cd /tmp
curl -fsSL -o clt.zip https://dl.google.com/android/repository/commandlinetools-linux_latest.zip
unzip -q clt.zip -d /tmp
mv /tmp/cmdline-tools ~/Android/Sdk/cmdline-tools/latest   # must be named "latest"
```

### 5.2 Install SDK packages (~5 GB on disk)

```bash
export ANDROID_HOME=~/Android/Sdk
SM=$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager
yes | $SM --licenses
$SM --install "platform-tools" "emulator" "platforms;android-35" "system-images;android-35;google_apis;x86_64"
```

| Package | What it is |
|---|---|
| `platform-tools` | `adb` |
| `emulator` | The emulator program |
| `platforms;android-35` | Android 15 API files |
| `system-images;…;x86_64` | The Android 15 OS image the virtual phone boots (largest download, 3.5 GB unzipped) |

`google_apis` images include Google services but **no Play Store**. That's fine, because Expo installs Expo Go directly.

### 5.3 Make the tools permanent

Add to `~/.bashrc`:

```bash
export ANDROID_HOME=$HOME/Android/Sdk
export PATH=$ANDROID_HOME/platform-tools:$ANDROID_HOME/emulator:$ANDROID_HOME/cmdline-tools/latest/bin:$PATH
```

### 5.4 Create a virtual device (AVD)

```bash
echo no | avdmanager create avd -n sandypay \
  -k "system-images;android-35;google_apis;x86_64" -d pixel_7 --force
```

`echo no` answers "create a custom hardware profile?". `-d pixel_7` copies a Pixel 7's screen size (1080×2400).

### 5.5 Boot it

```bash
emulator -avd sandypay -gpu swiftshader_indirect -memory 3072 -no-snapshot -no-boot-anim &
adb wait-for-device
until [ "$(adb shell getprop sys.boot_completed | tr -d '\r')" = 1 ]; do sleep 3; done
adb devices        # expect: emulator-5554  device
```

- `-gpu swiftshader_indirect` renders in software, which works on any machine. On a good GPU, try `-gpu host` for speed.
- `-no-snapshot` gives a clean boot every time. Drop it to resume where you left off (much faster).
- `sys.boot_completed = 1` is the reliable "Android is ready" signal. `adb wait-for-device` alone returns too early.

This booted in about 15 seconds here.

---

## 6. Running the app

Backend first, in separate terminals from the repo root:

```bash
make up && make migrate && make seed     # once
make serve                               # terminal 1
make relay                               # terminal 2
make reconcile                           # terminal 3
make notify                              # terminal 4
```

Then the app:

```bash
cd mobile
EXPO_PUBLIC_SANDYPAY_API_URL=http://10.0.2.2:8080 npx expo start --android
```

What happens:

1. Metro starts on port 8081.
2. Expo detects the emulator over `adb`.
3. **First run only:** it downloads and installs Expo Go. This took a few minutes here.
4. It opens `exp://<your-LAN-IP>:8081` in Expo Go.
5. Metro bundles the app (`Android Bundled 4688ms … (1677 modules)`), and the home screen appears.

Useful keys in the `expo start` terminal:

| Key | Action |
|---|---|
| `r` | Reload the app |
| `m` | Open the developer menu on the device |
| `j` | Open the JS debugger (Chrome DevTools) |
| `a` | Open on Android again |

Saving a `.tsx` file updates the app instantly through **Fast Refresh**, and keeps component state.

---

## 7. The testing ladder

We tested from cheapest to most realistic. Each level catches problems the one before it can't.

```mermaid
flowchart TB
    A["1. Type check<br/>npx tsc --noEmit"] --> B["2. Pure-logic tests<br/>node lib/session.check.ts"]
    B --> C["3. Bundle check<br/>npx expo export"]
    C --> D["4. Backend smoke test<br/>scripts/smoke.sh"]
    D --> E["5. Manual end-to-end<br/>in the emulator"]
```

### Level 1: type check (seconds)

```bash
cd mobile
npx tsc --noEmit
```

This catches wrong props, typos and bad imports without running anything. It must print nothing. See debugging story #3 for the two errors it found.

### Level 2: pure-logic tests (milliseconds)

Logic that doesn't touch React Native, like parsing a session ID out of a link or formatting rupees, lives in `lib/session.ts`. It has no React Native imports, so plain Node can test it:

```bash
node --experimental-strip-types lib/session.check.ts
# session helpers ok
```

`lib/session.check.ts` uses `node:assert`:

```ts
assert.equal(parseSessionId('sandypay://pay?session=cs_abc123'), 'cs_abc123');
assert.equal(parseSessionId('upi://pay?pa=x@y'), null);
assert.equal(parseSessionId('%E0%A4%A'), null);      // malformed URL must not crash
assert.equal(formatAmount(49900), '₹499.00');
```

**Lesson:** keep business logic in plain `.ts` files, away from components, so it can be tested without a phone. `--experimental-strip-types` lets Node run TypeScript directly (Node 22.6+). Later you can switch to Jest via `jest-expo` for component tests; we didn't need it yet.

### Level 3: bundle check (about 30 seconds, no device needed)

```bash
CI=1 npx expo export --platform android --output-dir /tmp/sandypay-export
# › android bundles (1): _expo/static/js/android/entry-….hbc (3.7MB)
```

This runs the real production bundling pipeline (Babel, NativeWind, Metro, Hermes bytecode). It catches config and dependency problems that `tsc` can't see. It's how we found debugging story #4 **before** touching the emulator. `CI=1` makes Expo non-interactive.

### Level 4: backend smoke test

The app is only as good as the API it calls, so the backend has its own checks (repo root):

```bash
make test                               # Go unit tests + SDK tests
make test-integration                   # real Postgres + Kafka, isolated test DB
node --test sdk/js/sandypay.test.mjs    # Node SDK
bash scripts/smoke.sh                   # 25 live checks against the running stack
```

`smoke.sh` prints `PASS`/`FAIL` per check: auth, idempotency, UPI scenarios, bank account debits, pending resolution, 3DS, refunds, settlement and reconciliation, webhooks, and pages. It ended `passed=25 failed=0`.

### Level 5: manual end-to-end in the emulator

The script we followed:

1. Open the app and confirm the home screen renders.
2. Enter PIN `1234` → **Check balance** → a balance appears. This proves the app reaches the API at `10.0.2.2`.
3. Create a real order and checkout session as a merchant would:

   ```bash
   KEY=sk_test_sandypay_local_only
   OID=$(curl -fsS localhost:8080/v1/orders -H "Authorization: Bearer $KEY" \
     -H "Idempotency-Key: emu-$(date +%s)" -H 'Content-Type: application/json' \
     -d '{"amount_minor":49900,"currency":"INR","receipt":"booking_42"}' | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
   SID=$(curl -fsS localhost:8080/v1/checkout/sessions -H "Authorization: Bearer $KEY" \
     -H 'Content-Type: application/json' -d "{\"order_id\":\"$OID\"}" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
   echo $SID
   ```

4. Open that session in the app (section 8.3).
5. Confirm the screen shows **₹499.00 / Receipt booking_42**, enter PIN `1234`, and tap **Pay**.
6. Confirm **"Payment successful"**.
7. **Cross-check the backend agrees.** Don't trust the UI alone:

   ```bash
   curl -fsS localhost:8080/v1/checkout/$SID | grep -o '"payment_status":"[a-z]*"'   # succeeded
   curl -fsS localhost:8080/v1/bank/accounts/balance -H 'Content-Type: application/json' \
     -d '{"vpa":"sandy@sandypay","pin":"1234"}'                                      # dropped by 49900
   ```

8. Look at every screenshot for anything wrong. This is how debugging story #7 was found.

Screenshots from this run are in `docs/screenshots/`.

---

## 8. Driving the emulator from the terminal (adb)

You can click the emulator window with your mouse. These commands let you script it, take screenshots, and repeat tests exactly.

### 8.1 Inspect

```bash
adb devices                                      # is the emulator connected?
adb shell pm list packages | grep exponent       # is Expo Go installed? (host.exp.exponent)
adb exec-out screencap -p > screen.png           # screenshot to your laptop
adb logcat '*:E'                                 # native error logs (Ctrl+C to stop)
```

### 8.2 Interact

```bash
adb shell input tap 540 1237          # tap at x=540, y=1237 (pixels on the 1080×2400 screen)
adb shell input text 1234             # type text into the focused field
adb shell input keyevent 111          # ESC: hide the keyboard
adb shell input keyevent KEYCODE_BACK # Android back button
adb shell input keyevent KEYCODE_DEL  # backspace
adb shell input keyevent 82           # open the Expo/React Native dev menu
```

**Finding coordinates:** take a screenshot, open it in an image viewer, and read the pixel position of the button. The screenshot's pixels match `input tap` coordinates exactly.

Tip, not used here: `adb shell uiautomator dump && adb pull /sdcard/window_dump.xml` gives every element's bounds as XML. It's more robust than guessing pixels.

### 8.3 Deep link straight to a screen

```bash
adb shell am start -a android.intent.action.VIEW \
  -d "exp://192.168.0.119:8081/--/pay?session=$SID" host.exp.exponent
```

In Expo Go, everything after `/--/` is the Expo Router path. This opens `/pay?session=…` directly. It's far more reliable than typing a 35-character ID with `input text`. In a development build the same link is `sandypay://pay?session=…`.

Find your LAN IP in the `expo start` output (`› Opening exp://192.168.0.119:8081`) or with `hostname -I`.

---

## 9. Debugging stories: every problem we hit and how it was solved

Each story follows the same loop: **read the exact error → form one hypothesis → make the smallest fix → re-run the same check.**

### #1 `npm ERESOLVE` on install
- **Symptom:** `peer react@"^19.3.1" from react-dom@19.3.1 … Found: react@19.3.0`.
- **Cause:** npm 7+ strict peer-dependency resolution across Expo's pinned React version.
- **Fix:** `legacy-peer-deps=true` in `mobile/.npmrc`, scoped to this project, not global.
- **Lesson:** don't reach for `--force`. Read which two packages disagree and decide whether the mismatch is real.

### #2 React Native Reusables CLI hung
- **Symptom:** `npx @react-native-reusables/cli add …` produced no output for minutes.
- **Decision:** the components are copy-paste by design, so writing the few we needed was faster than debugging the CLI. The same `cn()` + `cva` pattern keeps them compatible with future official ones.
- **Lesson:** cap how long you wait on a tool. Use `timeout 120 <cmd>` so a hang becomes an error.

### #3 Two TypeScript errors
- `error TS5101: Option 'baseUrl' is deprecated and will stop functioning in TypeScript 7.0`
  **Fix:** removed `baseUrl`. `paths` alone works in TS 6.
- `error TS2882: Cannot find module … '../global.css'`
  **Fix:** `declare module '*.css';` in `nativewind-env.d.ts`.
- **Lesson:** TypeScript errors name the file, line and option. Fix exactly that.

### #4 Bundle failed: Reanimated plugin crash
- **Symptom:** `npx expo export` failed with a stack trace ending in `react-native-reanimated/plugin/index.js`.
- **Cause:** Reanimated 4 moved its engine into a separate package, `react-native-worklets`. NativeWind's install docs say this for Expo SDK 57+.
- **Fix:** `npx expo install react-native-worklets`, then re-ran the export, which succeeded.
- **Lesson:** read the **bottom** of a JS stack trace for the package that crashed, then check that package's install docs.

### #5 Expo developer menu covering the app
- **Symptom:** the first screenshot showed a bottom sheet with "Reload / Go home / Toggle performance monitor".
- **Cause:** Expo Go shows its dev menu on the first launch of a project. It's not a bug.
- **Fix:** tap its ✕ (`adb shell input tap 970 1080`).

### #6 Android stylus "Try out your stylus" popup
- **Symptom:** after `adb shell input text`, a full-screen stylus tutorial appeared and swallowed the typing.
- **Cause:** Android 15's handwriting feature reacts to injected input.
- **Fix:** dismiss with `KEYCODE_BACK`, then turn it off for good:
  ```bash
  adb shell settings put secure stylus_handwriting_enabled 0
  ```
  For long values we switched to a deep link (section 8.3) instead of typing.

### #7 A real app bug: status badge stayed "open" after paying
- **Symptom:** the screenshot showed **"Payment successful"** but the badge above it still said **open**.
- **Diagnosis:** `pay()` saved the payment result but never re-fetched the checkout session, so `session.status` was stale. The backend was right; `curl /v1/checkout/$SID` said `completed`.
- **Fix** (`app/pay.tsx`):
  ```ts
  setPayment(result);
  setSession(await getCheckout(sessionId)); // refresh derived status from the server
  ```
- **Verified:** `tsc` clean, Fast Refresh reloaded the app, a fresh ₹199 payment showed the **completed** badge.
- **Lesson:** when the UI shows two pieces of state, check that both come from the same moment. Here the server is the source of truth.

### General debugging toolkit

| Problem | First thing to try |
|---|---|
| Red error screen in the app | Read the message plus the first stack line from **your** code; check the `expo start` terminal |
| Change not showing | Press `r` in the Expo terminal; else `npx expo start -c` (clears Metro cache) |
| `Network request failed` | Wrong host: the emulator needs `10.0.2.2`, a phone needs your LAN IP; is the API running? (`curl localhost:8080/healthz`) |
| Native crash, app closes | `adb logcat '*:E'` |
| Weird dependency behaviour | `npx expo install --check` (lists version mismatches) |
| Styles (`className`) ignored | Is `global.css` imported in `_layout.tsx`? Is the file under `content` in `tailwind.config.js`? Restart with `-c` |
| Need to inspect a value | `console.log` prints in the `expo start` terminal; `j` opens a full debugger |

---

## 10. The full SDLC we followed

```mermaid
flowchart LR
    R["Requirements<br/>(wallet: scan, pay, balance)"] --> D["Design<br/>(screens, API contract)"]
    D --> S["Setup<br/>(sections 3-5)"]
    S --> I["Implement<br/>(screens + lib)"]
    I --> T1["Static checks<br/>tsc, self-checks"]
    T1 --> T2["Bundle check<br/>expo export"]
    T2 --> T3["Run in emulator"]
    T3 --> T4["Manual E2E +<br/>backend cross-check"]
    T4 -->|"bug found"| I
    T4 --> Doc["Document<br/>(this file)"]
```

1. **Requirements:** a sandbox wallet that pays a SandyPay checkout by QR or link, handles pending payments, and shows a bank balance.
2. **Design:** three screens (home, scan, pay) and three API calls (`GET /v1/checkout/{id}`, `POST /v1/checkout/{id}/pay`, `POST /v1/bank/accounts/balance`). The backend owns all money logic; the app only displays and submits.
3. **Setup:** sections 3 to 5.
4. **Implement:** pure logic first (`lib/session.ts`), then API calls (`lib/checkout.ts`), then screens.
5. **Static checks:** `tsc` and `session.check.ts` on every change.
6. **Bundle check:** `expo export` before ever opening the emulator.
7. **Run:** emulator plus `expo start`.
8. **Manual E2E:** the script in section 7, level 5, always cross-checked against the API with `curl`.
9. **Fix and re-verify:** debugging story #7, through the same checks again.
10. **Document:** this guide.

---

## 11. What we didn't test, and how to later

| Gap | Why | How to test it |
|---|---|---|
| Real QR scanning | The emulator camera is simulated | Use a physical phone with Expo Go on the same Wi-Fi: `EXPO_PUBLIC_SANDYPAY_API_URL=http://<LAN-IP>:8080 npx expo start`, scan the terminal QR, then scan a checkout page QR |
| `sandypay://` links | Expo Go only handles `exp://` | Make a dev build: `npx expo run:android` (needs the SDK from section 5 and installs Gradle deps; first build takes a while), then `adb shell am start -d "sandypay://pay?session=…"` |
| iOS | Needs a Mac for the simulator | Expo Go on an iPhone works for JS-only testing |
| Automated UI tests | Not set up yet | Maestro (`maestro test flow.yaml`) drives the app the way our `adb` commands did, but declaratively. Jest + `jest-expo` + React Native Testing Library for component tests |
| Installable APK for others | Not needed yet | Expo's EAS Build: `npx eas-cli build -p android --profile preview` (free plan has a monthly build limit) |

---

## 12. Cheat sheet

```bash
# ── one-time ──────────────────────────────────────────────
export ANDROID_HOME=$HOME/Android/Sdk
export PATH=$ANDROID_HOME/platform-tools:$ANDROID_HOME/emulator:$ANDROID_HOME/cmdline-tools/latest/bin:$PATH

# ── every session ─────────────────────────────────────────
cd ~/projects/sandypay
make up                                    # Postgres + Kafka
make serve & make relay & make reconcile & make notify &
emulator -avd sandypay -gpu swiftshader_indirect &
cd mobile && EXPO_PUBLIC_SANDYPAY_API_URL=http://10.0.2.2:8080 npx expo start --android

# ── before you commit ─────────────────────────────────────
npx tsc --noEmit
node --experimental-strip-types lib/session.check.ts
CI=1 npx expo export --platform android --output-dir /tmp/export
cd .. && make test && bash scripts/smoke.sh

# ── adding things ─────────────────────────────────────────
npx expo install <native-package>          # NOT npm install
npm install <pure-js-package>
# new screen = new file in app/, e.g. app/history.tsx -> router.push('/history')

# ── emulator control ──────────────────────────────────────
adb exec-out screencap -p > s.png
adb shell input tap X Y ; adb shell input text abc ; adb shell input keyevent 111
adb shell am start -a android.intent.action.VIEW -d "exp://<LAN-IP>:8081/--/pay?session=cs_…" host.exp.exponent
adb logcat '*:E'

# ── when stuck ────────────────────────────────────────────
npx expo start -c                          # clear Metro cache
npx expo install --check                   # version mismatches
curl localhost:8080/healthz                # is the API up?
```

**Test data:** UPI `sandy@sandypay` PIN `1234` (real fake balance); `success@sandypay`, `failure@sandypay`, `pending@sandypay`; cards `tok_success`, `tok_3ds` (OTP `123456`); merchant key `sk_test_sandypay_local_only`.