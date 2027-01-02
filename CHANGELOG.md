# Changelog

## [0.1.54](https://github.com/anatolykoptev/ox-say/compare/v0.1.53...v0.1.54) (2027-01-02)


### Fixed

* **stt:** ship the tensor convolution kernels GigaAM needs on an M5 ([#896](https://github.com/anatolykoptev/ox-say/issues/896)) ([9f35e47](https://github.com/anatolykoptev/ox-say/commit/9f35e47218ba38003b8434ed167f2a68a814a08c))

## [0.1.53](https://github.com/anatolykoptev/ox-say/compare/v0.1.52...v0.1.53) (2027-01-02)


### Added

* choose the speech recognizer by language (GigaAM-v4, Parakeet, TinyASR) ([#894](https://github.com/anatolykoptev/ox-say/issues/894)) ([22efc19](https://github.com/anatolykoptev/ox-say/commit/22efc19f6c97b5ffac6407c26260ad3e7adf8e57))


### Fixed

* **dictation:** keep a recording the service could not transcribe ([#891](https://github.com/anatolykoptev/ox-say/issues/891)) ([915ad19](https://github.com/anatolykoptev/ox-say/commit/915ad1967edf4ad54dd9d20dab2d8ce08fbefe00))

## [0.1.52](https://github.com/anatolykoptev/ox-say/compare/v0.1.51...v0.1.52) (2026-12-31)


### Fixed

* **app:** play meeting audio without going through a system proxy ([#886](https://github.com/anatolykoptev/ox-say/issues/886)) ([f969edf](https://github.com/anatolykoptev/ox-say/commit/f969edf7c1215b22cb8dc2a49f28f44dc143d880)), closes [#883](https://github.com/anatolykoptev/ox-say/issues/883)
* **daemon:** use a free port when an engine's default port is taken ([#887](https://github.com/anatolykoptev/ox-say/issues/887)) ([28f179f](https://github.com/anatolykoptev/ox-say/commit/28f179fec8a036bb32e7ecf47b0b602dd93b0f76)), closes [#884](https://github.com/anatolykoptev/ox-say/issues/884) [#770](https://github.com/anatolykoptev/ox-say/issues/770)
* **engine:** keep a sentence the finish re-decode drops ([#889](https://github.com/anatolykoptev/ox-say/issues/889)) ([6968596](https://github.com/anatolykoptev/ox-say/commit/6968596dcdd67a8fcfb05dfb9c7b25c6f212c911)), closes [#390](https://github.com/anatolykoptev/ox-say/issues/390)

## [0.1.51](https://github.com/anatolykoptev/ox-say/compare/v0.1.50...v0.1.51) (2026-12-31)


### Added

* **command:** baseline-gated reply read, min cut stem, ambiguous tabs, cheaper collector ([#841](https://github.com/anatolykoptev/ox-say/issues/841)) ([48f7c82](https://github.com/anatolykoptev/ox-say/commit/48f7c8289510a0d41f1ae74252b1625b00c36a38))
* **command:** command session, client, exclusive window and real backend ([#838](https://github.com/anatolykoptev/ox-say/issues/838)) ([4f9fb3e](https://github.com/anatolykoptev/ox-say/commit/4f9fb3e683df0c23e06722a98452b3ac5e5bf3f4))
* **command:** deterministic verbs (menu, open url/path, wait until, punctuation keys) ([#843](https://github.com/anatolykoptev/ox-say/issues/843)) ([f0c83e7](https://github.com/anatolykoptev/ox-say/commit/f0c83e792e00a6e2157922a49904b3ce1f1f4d08))
* **command:** element state and values in the observation ([#840](https://github.com/anatolykoptev/ox-say/issues/840)) ([e5d75b4](https://github.com/anatolykoptev/ox-say/commit/e5d75b4508eb386fb5e6ad2e5ccbf5550eaacc97))
* **command:** eval suite and GET /v1/command/stats ([#839](https://github.com/anatolykoptev/ox-say/issues/839)) ([b57ab24](https://github.com/anatolykoptev/ox-say/commit/b57ab2445a4595572a49879c0b6835dd76a9a6ca))
* **command:** headless --command-drive entry into the real command session ([#857](https://github.com/anatolykoptev/ox-say/issues/857)) ([cae69e2](https://github.com/anatolykoptev/ox-say/commit/cae69e22dc88e22a43431f7039497da0507300ac))
* **command:** hold the command key to speak a command ([#852](https://github.com/anatolykoptev/ox-say/issues/852)) ([b4eb8d5](https://github.com/anatolykoptev/ox-say/commit/b4eb8d577b5b932e6939800c2504433c5be96fe1))
* **command:** locate agent chats and plan a confirmed hand-off ([#833](https://github.com/anatolykoptev/ox-say/issues/833)) ([9cdca74](https://github.com/anatolykoptev/ox-say/commit/9cdca74d0ef879ed668a8f31f653eef065180ea6))
* **command:** log model, attempts, skips and first-line time per turn ([#870](https://github.com/anatolykoptev/ox-say/issues/870)) ([f61d536](https://github.com/anatolykoptev/ox-say/commit/f61d536b9acad8e7ec28b944924867b368735d43))
* **command:** look - screenshot turns, analyze mode, leaner request path ([#845](https://github.com/anatolykoptev/ox-say/issues/845)) ([8537cb4](https://github.com/anatolykoptev/ox-say/commit/8537cb42739dd93d882588f94a321275ad2c52cf))
* **command:** parser, executor, hotkey table, confirm policy ([#832](https://github.com/anatolykoptev/ox-say/issues/832)) ([6cb0699](https://github.com/anatolykoptev/ox-say/commit/6cb06992da6374d3416930cf9135a0d9aaeca265))
* **command:** pause on user input, resume when the user lets go ([#847](https://github.com/anatolykoptev/ox-say/issues/847)) ([9f2d93b](https://github.com/anatolykoptev/ox-say/commit/9f2d93bd348d851037163c5196ebb20b072ce546))
* **command:** POST /v1/command/turn streams command lines from the local model ([#830](https://github.com/anatolykoptev/ox-say/issues/830)) ([cc74d1f](https://github.com/anatolykoptev/ox-say/commit/cc74d1f75b676a9bd627c82afbd52194acf62111))
* **command:** reveal background chats, read replies, share the observation walk ([#836](https://github.com/anatolykoptev/ox-say/issues/836)) ([32ad8bf](https://github.com/anatolykoptev/ox-say/commit/32ad8bfff35d3c07e1d0efb89460123db3f919df))
* **command:** safety v2, one risk policy ([#842](https://github.com/anatolykoptev/ox-say/issues/842)) ([4343021](https://github.com/anatolykoptev/ox-say/commit/434302136df513bc18f03f3a11ed975d8c2390f0))
* **command:** Screen Recording row in Permissions for look ([#850](https://github.com/anatolykoptev/ox-say/issues/850)) ([902c488](https://github.com/anatolykoptev/ox-say/commit/902c488643aa47ab33d0f422eaafdb02335377e2))
* **command:** separate, configurable model for command turns ([#863](https://github.com/anatolykoptev/ox-say/issues/863)) ([7fd6084](https://github.com/anatolykoptev/ox-say/commit/7fd6084f3da8e855ad2c14ebfbc1fbe302da010e))
* **command:** serve look with a window screenshot on the next turn ([#851](https://github.com/anatolykoptev/ox-say/issues/851)) ([b17cc23](https://github.com/anatolykoptev/ox-say/commit/b17cc2357852257cb1f665d11b97d4013fa4351d))
* **command:** settle on AX notifications, poll as fallback ([#848](https://github.com/anatolykoptev/ox-say/issues/848)) ([8a78077](https://github.com/anatolykoptev/ox-say/commit/8a78077961d5b6944464117edcbe32865c84c78b))
* **command:** stop layer for command runs ([#831](https://github.com/anatolykoptev/ox-say/issues/831)) ([ae939d0](https://github.com/anatolykoptev/ox-say/commit/ae939d07977f0e66fb980702cd65516ec0c53959))
* **command:** voice endpointer for command mode ([#837](https://github.com/anatolykoptev/ox-say/issues/837)) ([d60384b](https://github.com/anatolykoptev/ox-say/commit/d60384b8d7df0ae3be5be265bda0776bc969361b))
* **command:** voice layer - spoken stop, yes/no confirm, streamed corrections ([#846](https://github.com/anatolykoptev/ox-say/issues/846)) ([1049be0](https://github.com/anatolykoptev/ox-say/commit/1049be0226d73c173a0166a77f7eee2e8b9db044))
* **command:** window observation and id/label element map ([#829](https://github.com/anatolykoptev/ox-say/issues/829)) ([95281f9](https://github.com/anatolykoptev/ox-say/commit/95281f91a32a1fe5df409cee95bc7a1f1f6eaf27))
* **command:** window screenshot capture for look ([#835](https://github.com/anatolykoptev/ox-say/issues/835)) ([c010c29](https://github.com/anatolykoptev/ox-say/commit/c010c2991b35098a6412a70b5bb66e2ed243af7a))


### Fixed

* **app:** keep the app's daemon requests away from system proxies ([#882](https://github.com/anatolykoptev/ox-say/issues/882)) ([c9002f5](https://github.com/anatolykoptev/ox-say/commit/c9002f55684b3c733b099573c0c66b7c2955a829))
* **command:** do not hold a command turn for the dictation quiet window ([#853](https://github.com/anatolykoptev/ox-say/issues/853)) ([db0bb13](https://github.com/anatolykoptev/ox-say/commit/db0bb13117a8c31cc81c4828e05390972a92365b))
* **command:** done stands alone, repeated failures escalate ([#844](https://github.com/anatolykoptev/ox-say/issues/844)) ([b8c537a](https://github.com/anatolykoptev/ox-say/commit/b8c537a18b43bc3e572b6e02de5f30f90ae31b87))
* **command:** end a run that only repeats its say on an unchanged screen ([#860](https://github.com/anatolykoptev/ox-say/issues/860)) ([41ec999](https://github.com/anatolykoptev/ox-say/commit/41ec999a09e9c9c6f1402771d46951369f5c8f9f))
* **command:** fall back on a truncated reply, more headroom for hosted models ([#864](https://github.com/anatolykoptev/ox-say/issues/864)) ([d06ac8c](https://github.com/anatolykoptev/ox-say/commit/d06ac8cf5ea575419841bd7bb67ef583fb851f22))
* **command:** follow an opened app only once it is frontmost ([#858](https://github.com/anatolykoptev/ox-say/issues/858)) ([c74e682](https://github.com/anatolykoptev/ox-say/commit/c74e6824d2006fbea08e25f36d938fd5426a1aa5))
* **command:** observe the real window and the focused field editor ([#869](https://github.com/anatolykoptev/ox-say/issues/869)) ([9cd0c94](https://github.com/anatolykoptev/ox-say/commit/9cd0c94b7d1a82bbd24b8fc8dfb8ef4ada4f73c6))
* **command:** repeat guard catches short action cycles ([#868](https://github.com/anatolykoptev/ox-say/issues/868)) ([5d12604](https://github.com/anatolykoptev/ox-say/commit/5d126043c203967d5b4b42690418740c8a468337))
* **command:** repeat guard ignores navigation, sharper stuck tests ([#867](https://github.com/anatolykoptev/ox-say/issues/867)) ([3494b9c](https://github.com/anatolykoptev/ox-say/commit/3494b9c32a5d04169bfa6fd32e0d4e77c61754ac))
* **command:** resolve running apps and CoreServices; open folders without a confirm ([#861](https://github.com/anatolykoptev/ox-say/issues/861)) ([b144ab9](https://github.com/anatolykoptev/ox-say/commit/b144ab997b84de37917bece4951f428feee8c3d0))
* **command:** stop repeated identical actions; show placeholder-only fields as empty ([#866](https://github.com/anatolykoptev/ox-say/issues/866)) ([50fa4b2](https://github.com/anatolykoptev/ox-say/commit/50fa4b20cae2ded38718347e55c9e793d6be8cba))
* **command:** tighten prompt after live runs (open URL/path, empty editor, done evidence) ([#865](https://github.com/anatolykoptev/ox-say/issues/865)) ([b9d86f3](https://github.com/anatolykoptev/ox-say/commit/b9d86f31ce2ecc673c06d8a326e4b5f873dba6ae))
* **command:** wait for an editable focus before text; reword done-ignored line ([#862](https://github.com/anatolykoptev/ox-say/issues/862)) ([dc9d98e](https://github.com/anatolykoptev/ox-say/commit/dc9d98e03117f7c2916e8b62b35fdb5f1136e819))
* **command:** withhold macOS permission prompts; menu never presses a submenu or stays open ([#859](https://github.com/anatolykoptev/ox-say/issues/859)) ([a36a383](https://github.com/anatolykoptev/ox-say/commit/a36a383e96ba8f0846df550d5e6bb3322b7c3cce))
* **hints:** the skip-pending path of HintGate honours the line bound ([#821](https://github.com/anatolykoptev/ox-say/issues/821)) ([ba86fc3](https://github.com/anatolykoptev/ox-say/commit/ba86fc3b50b446b14d210b7c88137777f85a81dc))
* **notes:** drop uniqueItems from the dedup schema so Splash accepts it ([#880](https://github.com/anatolykoptev/ox-say/issues/880)) ([c6095bb](https://github.com/anatolykoptev/ox-say/commit/c6095bb1454d64aca356f45521b888123e354def))
* **test:** deterministic refused port for dead-server tests ([#849](https://github.com/anatolykoptev/ox-say/issues/849)) ([402033f](https://github.com/anatolykoptev/ox-say/commit/402033f5a04bdfed2bcb03c22c47b92a3a22442c))


### Documentation

* live hints routes and privacy ([#825](https://github.com/anatolykoptev/ox-say/issues/825)) ([ce5b8da](https://github.com/anatolykoptev/ox-say/commit/ce5b8da182922af0eadd0345cc47ef0222214ddb))

## [0.1.50](https://github.com/anatolykoptev/ox-say/compare/v0.1.49...v0.1.50) (2026-12-11)


### Fixed

* **daemon:** reachable confirms an unlisted model with one chat ping ([#817](https://github.com/anatolykoptev/ox-say/issues/817)) ([346674b](https://github.com/anatolykoptev/ox-say/commit/346674b72774f9e2ddb3ff6a88b45b8557759167))
* **meeting:** a recording started during a call stops when the call ends ([#819](https://github.com/anatolykoptev/ox-say/issues/819)) ([90f60cd](https://github.com/anatolykoptev/ox-say/commit/90f60cd1e8b9338ee2ee955cbc8a10ac2aac0cfd))

## [0.1.49](https://github.com/anatolykoptev/ox-say/compare/v0.1.48...v0.1.49) (2026-12-10)


### Added

* **cue-card:** labeled hints button, listening line, settings anchors (H1b) ([#812](https://github.com/anatolykoptev/ox-say/issues/812)) ([d96ca1e](https://github.com/anatolykoptev/ox-say/commit/d96ca1e3b7937385c780ae607f2ae708862f6c9e))
* **cue-card:** the folded plate peeks at a new hint (S2) ([#810](https://github.com/anatolykoptev/ox-say/issues/810)) ([d1fad57](https://github.com/anatolykoptev/ox-say/commit/d1fad575720065ae611afd9d3949115175276cd4))
* **daemon:** confirm an external notes server answers ([#813](https://github.com/anatolykoptev/ox-say/issues/813)) ([0b8e733](https://github.com/anatolykoptev/ox-say/commit/0b8e733f1e461c58914d4a885387d5b13ce31b3a))
* **hints:** one authorization gate per live-hints session + demand token ([#803](https://github.com/anatolykoptev/ox-say/issues/803)) ([ffc4a4d](https://github.com/anatolykoptev/ox-say/commit/ffc4a4d5b488ccf8b4d42f74e3c6d1efd135b1ce))
* **meetings:** the recording plate unfolds into the cue card (S1b) ([#807](https://github.com/anatolykoptev/ox-say/issues/807)) ([c6289d6](https://github.com/anatolykoptev/ox-say/commit/c6289d6ddf82acb2431f66db3b85423289ce47b9))
* **settings:** confirm the external notes model server answers (app side of [#813](https://github.com/anatolykoptev/ox-say/issues/813)) ([#814](https://github.com/anatolykoptev/ox-say/issues/814)) ([687fd31](https://github.com/anatolykoptev/ox-say/commit/687fd31f8d0b9696900dde7f3fdb78e6c6e3b0b9))
* **settings:** hints section, status and native rows (H1a) ([#808](https://github.com/anatolykoptev/ox-say/issues/808)) ([158f334](https://github.com/anatolykoptev/ox-say/commit/158f334ab380563bd2a3282cc3a13b26aea93b18))
* **surface:** plate/card state reducer, geometry and size migration ([#797](https://github.com/anatolykoptev/ox-say/issues/797)) ([bfa2853](https://github.com/anatolykoptev/ox-say/commit/bfa285337489ba16b9a1de5c665f0793bf56bb33))


### Fixed

* **engine:** Status no longer reports a child that has already exited ([#806](https://github.com/anatolykoptev/ox-say/issues/806)) ([0ffdce2](https://github.com/anatolykoptev/ox-say/commit/0ffdce26848a333620ce5811afb58acee2334c56))

## [0.1.48](https://github.com/anatolykoptev/ox-say/compare/v0.1.47...v0.1.48) (2026-12-10)


### Added

* **hints:** app feed for live hints ([#795](https://github.com/anatolykoptev/ox-say/issues/795)) ([eaa279f](https://github.com/anatolykoptev/ox-say/commit/eaa279ff73e15f8c74c51811cc153fa3e0af8aa5))
* **meetings:** live hints worker, session manager and routes (daemon) ([#801](https://github.com/anatolykoptev/ox-say/issues/801)) ([fd12290](https://github.com/anatolykoptev/ox-say/commit/fd1229095241db783358757f9b875c9cbd21b116))
* **meetings:** live-hint core and streaming chat ([#796](https://github.com/anatolykoptev/ox-say/issues/796)) ([0649ade](https://github.com/anatolykoptev/ox-say/commit/0649adeda3398d8d307d1b483127a306f036f153))
* **meetings:** name the far side from the call window roster (daemon) ([#793](https://github.com/anatolykoptev/ox-say/issues/793)) ([71275ee](https://github.com/anatolykoptev/ox-say/commit/71275ee5434923a634645f5bf5f321739dc33a48))
* **meetings:** pin the audio player above the tabs ([#790](https://github.com/anatolykoptev/ox-say/issues/790)) ([fa974c3](https://github.com/anatolykoptev/ox-say/commit/fa974c395fcd30c5cb0093b169f1e14c324830ac))

## [0.1.47](https://github.com/anatolykoptev/ox-say/compare/v0.1.46...v0.1.47) (2026-12-09)


### Added

* **cue-card:** live transcript inside the cue card ([#788](https://github.com/anatolykoptev/ox-say/issues/788)) ([cfec415](https://github.com/anatolykoptev/ox-say/commit/cfec415944b72ea300f8e2b01b9ade7366062ec1))


### Fixed

* **meeting:** a refusal in a non-object body is still read for the never-clears decision ([#782](https://github.com/anatolykoptev/ox-say/issues/782)) ([#783](https://github.com/anatolykoptev/ox-say/issues/783)) ([8a51c66](https://github.com/anatolykoptev/ox-say/commit/8a51c669922079f92d592c4caac3d89b0df85511))
* **meeting:** keep the call's text on screen between recording stopped and notes done ([#786](https://github.com/anatolykoptev/ox-say/issues/786)) ([a2168a8](https://github.com/anatolykoptev/ox-say/commit/a2168a8123e9197cdb817572bf038d64a6337c36))

## [0.1.46](https://github.com/anatolykoptev/ox-say/compare/v0.1.45...v0.1.46) (2026-12-07)


### Added

* **daemon:** open-files base lookup tries every candidate base ([#777](https://github.com/anatolykoptev/ox-say/issues/777)) ([6a325bc](https://github.com/anatolykoptev/ox-say/commit/6a325bcf2f3c8d65e9fceab3078c62aa46900a90)), closes [#773](https://github.com/anatolykoptev/ox-say/issues/773)


### Fixed

* **meeting:** a refusal that can never clear is decided on the full message and not resubmitted ([#761](https://github.com/anatolykoptev/ox-say/issues/761)) ([#781](https://github.com/anatolykoptev/ox-say/issues/781)) ([111c016](https://github.com/anatolykoptev/ox-say/commit/111c01630b991c77de695212a7bf4a4f5d6fcb51))


### Changed

* **daemon:** drop the unused notes base wrappers and read the skip reason in one pass ([#778](https://github.com/anatolykoptev/ox-say/issues/778)) ([#780](https://github.com/anatolykoptev/ox-say/issues/780)) ([8280c8a](https://github.com/anatolykoptev/ox-say/commit/8280c8a2c18d2553eb53a3476b9e5585032efe5d))

## [0.1.45](https://github.com/anatolykoptev/ox-say/compare/v0.1.44...v0.1.45) (2026-12-06)


### Fixed

* **daemon:** log actionable notes-discovery skips at Info ([#774](https://github.com/anatolykoptev/ox-say/issues/774)) ([89e4d77](https://github.com/anatolykoptev/ox-say/commit/89e4d77ac4038a16be0513882f15009ae2032ae1)), closes [#773](https://github.com/anatolykoptev/ox-say/issues/773)
* **notes:** discover oMLX's base path without argv ([#776](https://github.com/anatolykoptev/ox-say/issues/776)) ([e45760e](https://github.com/anatolykoptev/ox-say/commit/e45760e6e340ec0698e747f8eb798b7b461dfa26))

## [0.1.44](https://github.com/anatolykoptev/ox-say/compare/v0.1.43...v0.1.44) (2026-12-06)


### Added

* **meetings:** live_captions null clears the choice back to the Mac default ([#618](https://github.com/anatolykoptev/ox-say/issues/618) item 2) ([#752](https://github.com/anatolykoptev/ox-say/issues/752)) ([c51a9ce](https://github.com/anatolykoptev/ox-say/commit/c51a9ce697f20c79a9d0a8719d2b78c755345b76))
* **notes:** use an already running oMLX instead of starting a second one ([#771](https://github.com/anatolykoptev/ox-say/issues/771)) ([34100a8](https://github.com/anatolykoptev/ox-say/commit/34100a892c01f8766855795718fc4d5d80e26087))


### Fixed

* **daemon:** a cut LLM stream ends with a stream_cut error, not a silent EOF ([#663](https://github.com/anatolykoptev/ox-say/issues/663)) ([#747](https://github.com/anatolykoptev/ox-say/issues/747)) ([7e1653f](https://github.com/anatolykoptev/ox-say/commit/7e1653fb8305a611e9ccab04974aa83507199543))
* **daemon:** a cut SSE stream drops its partial event and its terminal write has a fresh deadline ([#750](https://github.com/anatolykoptev/ox-say/issues/750)) ([#762](https://github.com/anatolykoptev/ox-say/issues/762)) ([8bbca3d](https://github.com/anatolykoptev/ox-say/commit/8bbca3db2cadead31353e5ae373cbb384d898208))
* **daemon:** a memory wait does not hide a failed notes engine in /status ([#683](https://github.com/anatolykoptev/ox-say/issues/683) item 3) ([#757](https://github.com/anatolykoptev/ox-say/issues/757)) ([1a1b19b](https://github.com/anatolykoptev/ox-say/commit/1a1b19b7d2f2f1cc0e0c6f090b5dee3f464e4714))
* **daemon:** an oversize llm endpoint body answers 413, not 400 ([#663](https://github.com/anatolykoptev/ox-say/issues/663)) ([#755](https://github.com/anatolykoptev/ox-say/issues/755)) ([fbabb5c](https://github.com/anatolykoptev/ox-say/commit/fbabb5c2b38641c0067c9009d9f9598b6a3de85a))
* **daemon:** meeting_live tells an unreadable meeting from a missing one ([#729](https://github.com/anatolykoptev/ox-say/issues/729)) ([f03588a](https://github.com/anatolykoptev/ox-say/commit/f03588aeba4985c48a9ff47451322ec7398c168d))
* **daemon:** the boost rebuild loads the dictionary under vetMu too ([#749](https://github.com/anatolykoptev/ox-say/issues/749)) ([#759](https://github.com/anatolykoptev/ox-say/issues/759)) ([a10e320](https://github.com/anatolykoptev/ox-say/commit/a10e32046d1c21a70c36a607a448f00a9cf6c7ee))
* **glossary:** "им" is a word, not an abbreviation, for sentence cuts ([#661](https://github.com/anatolykoptev/ox-say/issues/661)) ([#740](https://github.com/anatolykoptev/ox-say/issues/740)) ([a988e66](https://github.com/anatolykoptev/ox-say/commit/a988e66bd294c3f92d23bf8c717ec2cfa0cae7ec))
* **glossary:** a NUL is not a character the boost wire format carries ([#598](https://github.com/anatolykoptev/ox-say/issues/598) item 2) ([#751](https://github.com/anatolykoptev/ox-say/issues/751)) ([e0b3253](https://github.com/anatolykoptev/ox-say/commit/e0b32537eb3fdb159b5e182d97dc9ea87fe18e15))
* **glossary:** reject [@spoken-only](https://github.com/spoken-only) as a heard or meant form ([#726](https://github.com/anatolykoptev/ox-say/issues/726)) ([20f72e7](https://github.com/anatolykoptev/ox-say/commit/20f72e7c30dc5d290772bfc3ad45d7df539013f8))
* **glossary:** validate a filing before vetting, and load the dictionary once ([#600](https://github.com/anatolykoptev/ox-say/issues/600)) ([#748](https://github.com/anatolykoptev/ox-say/issues/748)) ([a42947e](https://github.com/anatolykoptev/ox-say/commit/a42947e4cb082ab1ffc7f89a2131f45b65024853))
* **mcp:** glossary_add texts admit that a vetted spelling can activate at once ([#638](https://github.com/anatolykoptev/ox-say/issues/638)) ([#744](https://github.com/anatolykoptev/ox-say/issues/744)) ([bd2f89c](https://github.com/anatolykoptev/ox-say/commit/bd2f89ce73031026e71b4363f4596045ad68dfb6))
* **meeting:** a 507 that can never clear is not waited out ([#683](https://github.com/anatolykoptev/ox-say/issues/683) item 1) ([#758](https://github.com/anatolykoptev/ox-say/issues/758)) ([a54dc34](https://github.com/anatolykoptev/ox-say/commit/a54dc3460ccc3623263d5748efbe441debb937b4))
* **meeting:** a cut-off glean answer is reported as cut_off, and the keep bound has one name ([#719](https://github.com/anatolykoptev/ox-say/issues/719) items 1-2) ([#765](https://github.com/anatolykoptev/ox-say/issues/765)) ([1614a4c](https://github.com/anatolykoptev/ox-say/commit/1614a4c9e16ffd25f412866a60815858ed9cc8a0))
* **meeting:** a memory refusal that arrives under HTTP 200 is waited out ([#683](https://github.com/anatolykoptev/ox-say/issues/683) item 2) ([#756](https://github.com/anatolykoptev/ox-say/issues/756)) ([94e7b5f](https://github.com/anatolykoptev/ox-say/commit/94e7b5ffd5179d0efbc2f3a0bd3d5667a00ed353))
* **meeting:** a stage run that does not use the echo canceller removes its stale published pair ([#633](https://github.com/anatolykoptev/ox-say/issues/633) item 1) ([#754](https://github.com/anatolykoptev/ox-say/issues/754)) ([426d16d](https://github.com/anatolykoptev/ox-say/commit/426d16de28547854554b9b4c6c86feb6ad75f1af))
* **meetings:** a short backchannel reply next to an echo run is not a garbled echo ([#627](https://github.com/anatolykoptev/ox-say/issues/627)) ([#745](https://github.com/anatolykoptev/ox-say/issues/745)) ([b69879d](https://github.com/anatolykoptev/ox-say/commit/b69879d554934ba0f2d5f1de082cd26c52d094b7))
* **notes:** a cancelled install does not publish a fresh pack ([#706](https://github.com/anatolykoptev/ox-say/issues/706) item 3) ([#739](https://github.com/anatolykoptev/ox-say/issues/739)) ([e232a25](https://github.com/anatolykoptev/ox-say/commit/e232a2574b6884304a96af2edb2a645df8f8fb5a))
* **notes:** a dedup answer cut off after the key reports cut_off ([#719](https://github.com/anatolykoptev/ox-say/issues/719)) ([#733](https://github.com/anatolykoptev/ox-say/issues/733)) ([269da52](https://github.com/anatolykoptev/ox-say/commit/269da5233ebe8b24e5bd99fe2fd888f1ccf52732))
* **notes:** a missing engine pack is repaired before the tier climb ([#735](https://github.com/anatolykoptev/ox-say/issues/735)) ([#737](https://github.com/anatolykoptev/ox-say/issues/737)) ([296b46a](https://github.com/anatolykoptev/ox-say/commit/296b46a2cda20ee273e4e66b7485fe6cedc65b44))
* **notes:** an id-less automatic install climbs back to the preferred tier ([#722](https://github.com/anatolykoptev/ox-say/issues/722)) ([#734](https://github.com/anatolykoptev/ox-say/issues/734)) ([c8193d9](https://github.com/anatolykoptev/ox-say/commit/c8193d9ab42d5fd2d892a15b79373e95d3177773))
* **notes:** classify a cut-off dedup object as cut_off; one keep-index minimum ([#728](https://github.com/anatolykoptev/ox-say/issues/728)) ([0ba46a8](https://github.com/anatolykoptev/ox-say/commit/0ba46a8b6581ffd8a08552c5f01a116ca85d017b))
* **notes:** log a diarization that skipped the slot split or fell back to CPU ([#686](https://github.com/anatolykoptev/ox-say/issues/686) item 1) ([#763](https://github.com/anatolykoptev/ox-say/issues/763)) ([0da3d4d](https://github.com/anatolykoptev/ox-say/commit/0da3d4d41ce0773ad14f1d8b1143b78f0144cc70))


### Performance

* **glossary:** applySegments joins whitespace runs once, not by repeated concatenation ([#653](https://github.com/anatolykoptev/ox-say/issues/653)) ([#743](https://github.com/anatolykoptev/ox-say/issues/743)) ([1adc55f](https://github.com/anatolykoptev/ox-say/commit/1adc55fb7abd2b1372cae84ae42b9755ec3c734d))


### Documentation

* **http-api:** a word the dictionary does not know counts as vetted ([#731](https://github.com/anatolykoptev/ox-say/issues/731)) ([a33e312](https://github.com/anatolykoptev/ox-say/commit/a33e31210780c6dd08706822dde3e704d0b10475))
* **http-api:** document JSON body requirement and per-tier default for notes-model install ([#725](https://github.com/anatolykoptev/ox-say/issues/725)) ([0be4395](https://github.com/anatolykoptev/ox-say/commit/0be43953e3acdf3829f455b2b9ac97b3057ab8c3))

## [0.1.43](https://github.com/anatolykoptev/ox-say/compare/v0.1.42...v0.1.43) (2026-12-02)


### Added

* **config:** MLX notes catalog row for Inkling-2-Mini on 36 GB and up ([#708](https://github.com/anatolykoptev/ox-say/issues/708)) ([b009261](https://github.com/anatolykoptev/ox-say/commit/b0092617a782bf4e21e4ac9a521db2e01333ce6a))
* **config:** notes catalog names engine, file manifest and OS gate ([#688](https://github.com/anatolykoptev/ox-say/issues/688)) ([cd93469](https://github.com/anatolykoptev/ox-say/commit/cd93469742e08fd9f6f839c39c6e0e69f72cd9e8))
* **daemon:** atomic, manifest-checked installs of MLX notes models and the engine pack ([#703](https://github.com/anatolykoptev/ox-say/issues/703)) ([7d535cf](https://github.com/anatolykoptev/ox-say/commit/7d535cfab3fbd8bfe85004232c35e328c2d94cfe))
* **daemon:** notes backends behind one interface; MLX runs on the oMLX pack ([#700](https://github.com/anatolykoptev/ox-say/issues/700)) ([d226c70](https://github.com/anatolykoptev/ox-say/commit/d226c7018f491dd8a7b984125855f854d0dec86b))
* **daemon:** notes installs reuse a verified local copy by APFS clone ([#711](https://github.com/anatolykoptev/ox-say/issues/711)) ([d212eba](https://github.com/anatolykoptev/ox-say/commit/d212eba1e0f381a4591423b7dd5ee2f4261c5358))
* **diar:** split a shared Nemotron slot by speaker embeddings (eDIAR rules) ([#684](https://github.com/anatolykoptev/ox-say/issues/684)) ([b3bf36b](https://github.com/anatolykoptev/ox-say/commit/b3bf36b05d712dbd9b116b51fceff4d7a5e3802a))
* **meeting:** cap the notes map schema arrays (points 45, action_items 12, numbers 63) ([#699](https://github.com/anatolykoptev/ox-say/issues/699)) ([8fba407](https://github.com/anatolykoptev/ox-say/commit/8fba407ce4d47d2168cf68e33be0975c2954b99c))
* **meeting:** fail closed on an unenforced notes schema ([#674](https://github.com/anatolykoptev/ox-say/issues/674)) ([b27dd3b](https://github.com/anatolykoptev/ox-say/commit/b27dd3ba569997cbb34b9f4717707d801837f730))
* **mlx-pack:** apply engine/mlx/patches to the installed oMLX ([#695](https://github.com/anatolykoptev/ox-say/issues/695)) ([c6bfdeb](https://github.com/anatolykoptev/ox-say/commit/c6bfdeb96415786800ab09d22831767d6d52e0af))
* **notes:** a Details section from a second pass, on by default ([#714](https://github.com/anatolykoptev/ox-say/issues/714)) ([ac2e03d](https://github.com/anatolykoptev/ox-say/commit/ac2e03d9a7698de8b935b93eea5ac68e475bfee8))
* **notes:** MLX tier rows - Inkling oQ3e/oQ2.5e, Qwen3.5 9B/4B on every Apple Silicon Mac from 16 GB ([#721](https://github.com/anatolykoptev/ox-say/issues/721)) ([299875a](https://github.com/anatolykoptev/ox-say/commit/299875a3c0e65a8ba9173079a7c43514e2a06682))
* **notes:** move arm64 installs to MLX without stopping notes ([#707](https://github.com/anatolykoptev/ox-say/issues/707)) ([82f91e6](https://github.com/anatolykoptev/ox-say/commit/82f91e6658b05a0b369b91ed1fad6039ae3f8530))
* **notes:** pin the oMLX 0.8.4 notes pack r2 ([#696](https://github.com/anatolykoptev/ox-say/issues/696)) ([4b86477](https://github.com/anatolykoptev/ox-say/commit/4b86477264cca68013651f41054a0b10d505e1ea))
* **scripts:** real-model release gate for MLX notes; notes performance docs ([#709](https://github.com/anatolykoptev/ox-say/issues/709)) ([6c07f11](https://github.com/anatolykoptev/ox-say/commit/6c07f119210cc47cdab26adfbbd37dcdf71ba82f))


### Fixed

* **ci:** upgrade test picks only app release tags as the baseline ([#720](https://github.com/anatolykoptev/ox-say/issues/720)) ([58dc980](https://github.com/anatolykoptev/ox-say/commit/58dc9807ad8172f47acdec1d274cad1273672a07))
* **daemon:** local-copy reuse hardening ([#716](https://github.com/anatolykoptev/ox-say/issues/716)) ([fe7c4ec](https://github.com/anatolykoptev/ox-say/commit/fe7c4ecb50b81229931b8890191645174a464bec))
* **daemon:** MLX install follow-ups from [#703](https://github.com/anatolykoptev/ox-say/issues/703) review ([#705](https://github.com/anatolykoptev/ox-say/issues/705)) ([7146311](https://github.com/anatolykoptev/ox-say/commit/7146311a8782f734d66a2fe459c7e7f8368ce35b))
* **meeting:** the 8 % voice bar folded real speakers of long meetings into the chair's voice ([#679](https://github.com/anatolykoptev/ox-say/issues/679)) ([8abddb9](https://github.com/anatolykoptev/ox-say/commit/8abddb9954bfb2fb52c00040ff2e30fa22a50728))
* **meeting:** wait out the notes server memory guard instead of losing the chunk ([#682](https://github.com/anatolykoptev/ox-say/issues/682)) ([fff632e](https://github.com/anatolykoptev/ox-say/commit/fff632e8c250cc9eaa1e6ec0ee159d1b2460cbdf))
* **mlx-pack:** build the git-dependency wheels reproducibly ([#697](https://github.com/anatolykoptev/ox-say/issues/697)) ([0c9babf](https://github.com/anatolykoptev/ox-say/commit/0c9babf62b30be66e61c4d51ff3f3699f970651a))
* **notes:** name why a glean dedup call failed; read Metal total on MLX installs ([#718](https://github.com/anatolykoptev/ox-say/issues/718)) ([40c10c5](https://github.com/anatolykoptev/ox-say/commit/40c10c569cfecdec17db2f3c1f7aa2e8f0a52acc))
* **notes:** turn thinking off the way the served model honours it; summary schema by default ([#713](https://github.com/anatolykoptev/ox-say/issues/713)) ([808cbe8](https://github.com/anatolykoptev/ox-say/commit/808cbe89cd5a1d2ded018f301d2c19c3e4c2794d))
* **test:** pin the diarization fetch tests to the Nemotron set ([#723](https://github.com/anatolykoptev/ox-say/issues/723)) ([6fb7223](https://github.com/anatolykoptev/ox-say/commit/6fb7223a302b2d13c9ac2510c1fb25c5d8732d79))

## [0.1.42](https://github.com/anatolykoptev/ox-say/compare/v0.1.41...v0.1.42) (2026-11-20)


### Added

* **app:** hide overlays from screen sharing by default ([#671](https://github.com/anatolykoptev/ox-say/issues/671)) ([c9f66d1](https://github.com/anatolykoptev/ox-say/commit/c9f66d155bbad43810825f0c3a8020722655cee2))

## [0.1.41](https://github.com/anatolykoptev/ox-say/compare/v0.1.40...v0.1.41) (2026-11-20)


### Added

* **meetings:** cue card — your notes in a see-through panel during the call ([#668](https://github.com/anatolykoptev/ox-say/issues/668)) ([92c5023](https://github.com/anatolykoptev/ox-say/commit/92c50232426bd5800d6d999912b78277326f8ead))

## [0.1.40](https://github.com/anatolykoptev/ox-say/compare/v0.1.39...v0.1.40) (2026-11-19)


### Added

* **app:** a setting to hide OxSay overlays from screen sharing and recordings ([#659](https://github.com/anatolykoptev/ox-say/issues/659)) ([8b7a3c0](https://github.com/anatolykoptev/ox-say/commit/8b7a3c0c9bcd868a6069e94234af5ba4cd61f427))
* **daemon:** serve the notes model over an OpenAI-compatible endpoint ([#537](https://github.com/anatolykoptev/ox-say/issues/537)) ([#643](https://github.com/anatolykoptev/ox-say/issues/643)) ([de46dfd](https://github.com/anatolykoptev/ox-say/commit/de46dfd309920cb243736b61e2ee0046f54d9b25))
* **glossary:** a recurring misrecognition in dictation counts as a sighting ([#645](https://github.com/anatolykoptev/ox-say/issues/645)) ([d046158](https://github.com/anatolykoptev/ox-say/commit/d046158c72483344aa5e8601d842d9aef6b1f287))
* **mcp:** meeting_live, the live transcript of the call being recorded ([#657](https://github.com/anatolykoptev/ox-say/issues/657)) ([291dea0](https://github.com/anatolykoptev/ox-say/commit/291dea0361b319de8f436762e767c35530aaf507))


### Documentation

* publish speech recognition accuracy before/after parakeet-ultra ([#665](https://github.com/anatolykoptev/ox-say/issues/665)) ([c704734](https://github.com/anatolykoptev/ox-say/commit/c70473471ac6ce2641b0df176d898beb54f16394))

## [0.1.39](https://github.com/anatolykoptev/ox-say/compare/v0.1.38...v0.1.39) (2026-11-18)


### Added

* **app:** a setting to hide the dictation pill ([#649](https://github.com/anatolykoptev/ox-say/issues/649)) ([eae19e1](https://github.com/anatolykoptev/ox-say/commit/eae19e1e9549760bc95a8390ad84fd8a53b429a1))
* **stt:** Cyrillic and mixed-script spoken forms in the code packs ([#651](https://github.com/anatolykoptev/ox-say/issues/651)) ([8dd830d](https://github.com/anatolykoptev/ox-say/commit/8dd830d501fa9d5da366b45dab972ff93fe71b00))
* **stt:** default to the parakeet-ultra q8_0 weights ([#655](https://github.com/anatolykoptev/ox-say/issues/655)) ([7af8e8c](https://github.com/anatolykoptev/ox-say/commit/7af8e8c95f42194acd21e4f047d709ec5c2c9d1a))

## [0.1.38](https://github.com/anatolykoptev/ox-say/compare/v0.1.37...v0.1.38) (2026-11-18)


### Added

* **app:** live captions — Settings toggle, plate opens the live page, last line in the recording row ([#611](https://github.com/anatolykoptev/ox-say/issues/611), [#612](https://github.com/anatolykoptev/ox-say/issues/612)) ([#642](https://github.com/anatolykoptev/ox-say/issues/642)) ([af48cea](https://github.com/anatolykoptev/ox-say/commit/af48cea8fe7925074f3fb8bc86e8c935b6ddcd4d))
* **stt:** code vocabulary packs for Python, Go and Rust ([#647](https://github.com/anatolykoptev/ox-say/issues/647)) ([afe2c9c](https://github.com/anatolykoptev/ox-say/commit/afe2c9cfe25d7451ac34accf1b26334b07bb5f1d))

## [0.1.37](https://github.com/anatolykoptev/ox-say/compare/v0.1.36...v0.1.37) (2026-11-17)


### Added

* **glossary:** let agents file pairs over MCP with glossary_add ([#635](https://github.com/anatolykoptev/ox-say/issues/635)) ([24398eb](https://github.com/anatolykoptev/ox-say/commit/24398eb89dcd2bbc3a6ac4f4687841f205c5fc35))


### Fixed

* **app:** drop the Unicode-string override from synthetic ⌘V/⌘C ([#637](https://github.com/anatolykoptev/ox-say/issues/637)) ([#639](https://github.com/anatolykoptev/ox-say/issues/639)) ([fb3fc1c](https://github.com/anatolykoptev/ox-say/commit/fb3fc1c1b1108508ce32ee2fd8a7e2e9d2617cbd))

## [0.1.36](https://github.com/anatolykoptev/ox-say/compare/v0.1.35...v0.1.36) (2026-11-17)


### Added

* **engine:** ox-aec — WebRTC AEC3 echo canceller for meeting audio ([#628](https://github.com/anatolykoptev/ox-say/issues/628)) ([84eb11e](https://github.com/anatolykoptev/ox-say/commit/84eb11e736dc3dc341449b0f4e41cd65421639a6))
* **meeting:** aec stage cancels the speakers' echo in the mic channel ([#632](https://github.com/anatolykoptev/ox-say/issues/632)) ([fe51a37](https://github.com/anatolykoptev/ox-say/commit/fe51a3740d311df01cbbd83da77509e84f7b92b0))
* **meeting:** ship ox-aec in every install and turn echo cancellation on by default ([#634](https://github.com/anatolykoptev/ox-say/issues/634)) ([a6d55ac](https://github.com/anatolykoptev/ox-say/commit/a6d55acd613008cdd899220e6544c31a2dccf8a6))

## [0.1.35](https://github.com/anatolykoptev/ox-say/compare/v0.1.34...v0.1.35) (2026-11-16)


### Fixed

* **dictation:** deliver the speakers-saved notice on the main actor ([#625](https://github.com/anatolykoptev/ox-say/issues/625)) ([d2121be](https://github.com/anatolykoptev/ox-say/commit/d2121be300d002dd06bc8267c07d3853be9b525c))
* **meeting:** remove speaker echo word by word, keep the owner's words ([#626](https://github.com/anatolykoptev/ox-say/issues/626)) ([a094834](https://github.com/anatolykoptev/ox-say/commit/a0948348e1414c4573341fd80090bf4cf9ac2a8e))

## [0.1.34](https://github.com/anatolykoptev/ox-say/compare/v0.1.33...v0.1.34) (2026-11-16)


### Added

* **clean:** clean up the voice in a file, from the Расшифровка page ([#616](https://github.com/anatolykoptev/ox-say/issues/616)) ([3202e62](https://github.com/anatolykoptev/ox-say/commit/3202e62127cb07f4a4baea0538ab43e8e075bdbf))
* **glossary:** activation per meant term, Russian case matching, threshold by length ([#588](https://github.com/anatolykoptev/ox-say/issues/588)) ([815862b](https://github.com/anatolykoptev/ox-say/commit/815862b1113b3c900948a3ae7db4167ad04f4624))
* **meetings:** live captions while a meeting records ([#597](https://github.com/anatolykoptev/ox-say/issues/597)) ([b6cc33c](https://github.com/anatolykoptev/ox-say/commit/b6cc33cc70536ae913998cc29b489059ca74cd01))
* **meetings:** per-app call tap for verified apps only, with diagnostics and an outside-playback notice ([#608](https://github.com/anatolykoptev/ox-say/issues/608)) ([c82d5f1](https://github.com/anatolykoptev/ox-say/commit/c82d5f126704b3d32c0a6018c7754ef1b7b438ed))
* **meetings:** sync the recording to disk every 2 s and hold the Mac awake while recording ([#607](https://github.com/anatolykoptev/ox-say/issues/607)) ([cc7bebb](https://github.com/anatolykoptev/ox-say/commit/cc7bebb1580cc2874d4fb42855ee189cc6f6e6fa))
* **notes:** report the GPU offload the notes child states in /status ([#590](https://github.com/anatolykoptev/ox-say/issues/590)) ([5b47546](https://github.com/anatolykoptev/ox-say/commit/5b47546468dc09e52fe30765edea8859f74ee29b))
* **voices:** report when the ref_text check could not run ([#589](https://github.com/anatolykoptev/ox-say/issues/589)) ([5a732e6](https://github.com/anatolykoptev/ox-say/commit/5a732e69c827dff49576858aece32c65ff149f8a)), closes [#440](https://github.com/anatolykoptev/ox-say/issues/440)
* **window:** live captions for the meeting being recorded ([#623](https://github.com/anatolykoptev/ox-say/issues/623)) ([0457f87](https://github.com/anatolykoptev/ox-say/commit/0457f87791080df13963436a8f5abe2950cabd6e))


### Fixed

* **clean:** verify.py's contract checks survive python -O ([#591](https://github.com/anatolykoptev/ox-say/issues/591)) ([a5bf7d2](https://github.com/anatolykoptev/ox-say/commit/a5bf7d2cbc712caf19b0c09789b1a2189b99a71d)), closes [#447](https://github.com/anatolykoptev/ox-say/issues/447)
* **dictation:** refuse the dictation start while a voice take records ([#602](https://github.com/anatolykoptev/ox-say/issues/602)) ([f3e23c9](https://github.com/anatolykoptev/ox-say/commit/f3e23c9fe11aee897a1bed75fa3d9c0d754d4edc))
* **meetings:** keep the first-time notes folder out of iCloud and meeting audio out of backups ([#605](https://github.com/anatolykoptev/ox-say/issues/605)) ([960c85e](https://github.com/anatolykoptev/ox-say/commit/960c85e4bdc7066fd8de6f58d2873573eb894d36))
* **shots:** compile the harness again, build it in CI, run render.sh without GNU timeout ([#587](https://github.com/anatolykoptev/ox-say/issues/587)) ([0c1f115](https://github.com/anatolykoptev/ox-say/commit/0c1f1158d2453dbe6f9fcb7a74771c9b7531539d))
* **shots:** fail loudly when the display is asleep or a capture fails ([#601](https://github.com/anatolykoptev/ox-say/issues/601)) ([24f57e5](https://github.com/anatolykoptev/ox-say/commit/24f57e5c6cb0cbef003d5d1ad97eacc3f3c1c75e))
* **speak:** a changed voice stales the page; a failed clip is told and cuts nothing ([#606](https://github.com/anatolykoptev/ox-say/issues/606)) ([610da44](https://github.com/anatolykoptev/ox-say/commit/610da44fd8227ff8241213e487ccd203eee203fe))
* **speak:** a notification target survives a daemon that does not answer ([#592](https://github.com/anatolykoptev/ox-say/issues/592)) ([73ceeaf](https://github.com/anatolykoptev/ox-say/commit/73ceeaf5365a2eed02ad421bf253239eb1d6b809)), closes [#513](https://github.com/anatolykoptev/ox-say/issues/513)
* **stt:** harden the term-boost wire format; log silent cuts; mutation evidence for [#576](https://github.com/anatolykoptev/ox-say/issues/576) ([#596](https://github.com/anatolykoptev/ox-say/issues/596)) ([def5090](https://github.com/anatolykoptev/ox-say/commit/def509020cbf755ad762666804774f9951f6bd61))
* **updater:** show why an install was refused; skip releases above this Mac's macOS ([#610](https://github.com/anatolykoptev/ox-say/issues/610)) ([a88a6f3](https://github.com/anatolykoptev/ox-say/commit/a88a6f38da235205add01176b17389631cd44e52))


### Changed

* **diar:** remove the pyannote speaker engine ([#594](https://github.com/anatolykoptev/ox-say/issues/594)) ([f28f646](https://github.com/anatolykoptev/ox-say/commit/f28f646990fd646b9154e2d72a9f17a4e05e2acc))


### Documentation

* **stt:** the dead-session comment names the 504 drain timeout ([#593](https://github.com/anatolykoptev/ox-say/issues/593)) ([243b81c](https://github.com/anatolykoptev/ox-say/commit/243b81c920b6f7ce8c66e5e550d90f9e9ce15353)), closes [#386](https://github.com/anatolykoptev/ox-say/issues/386)

## [0.1.33](https://github.com/anatolykoptev/ox-say/compare/v0.1.32...v0.1.33) (2026-11-15)


### Added

* glossary page and owner edit/purge ([#575](https://github.com/anatolykoptev/ox-say/issues/575)) ([926ba1f](https://github.com/anatolykoptev/ox-say/commit/926ba1f90b6d1cf87acf2a0f5aa6e2c4ef47f76b))
* **stt:** wire spoken-form decoder term boosting into the daemon (Stage B, supersedes [#574](https://github.com/anatolykoptev/ox-say/issues/574)) ([#576](https://github.com/anatolykoptev/ox-say/issues/576)) ([5f10527](https://github.com/anatolykoptev/ox-say/commit/5f1052768989368fe9436cca1b87e7d3fd4d1144))


### Fixed

* **daemon:** refusal quotes the real encoder window, not the test seam ([#565](https://github.com/anatolykoptev/ox-say/issues/565)) ([11d88dd](https://github.com/anatolykoptev/ox-say/commit/11d88dd62faea78a11084f571bc98d6ea9f2558e)), closes [#143](https://github.com/anatolykoptev/ox-say/issues/143)
* tech-debt batch A ([#561](https://github.com/anatolykoptev/ox-say/issues/561)) ([fbd63d0](https://github.com/anatolykoptev/ox-say/commit/fbd63d0ef6b138b494c0bcbd0fdce94013c76ffe))
* tech-debt batch B ([#563](https://github.com/anatolykoptev/ox-say/issues/563)) ([5ba319b](https://github.com/anatolykoptev/ox-say/commit/5ba319bc86393069855835f6eecb11527d7d1e8a))
* tech-debt batch D ([#567](https://github.com/anatolykoptev/ox-say/issues/567)) ([0c84b5e](https://github.com/anatolykoptev/ox-say/commit/0c84b5e0ed0c577dca61cc4cc0a0591769c9fc60))
* tech-debt batch E ([#562](https://github.com/anatolykoptev/ox-say/issues/562)) ([bfe8c16](https://github.com/anatolykoptev/ox-say/commit/bfe8c1695da79a3e7394f0ab136d81bbb50a2eec))
* tech-debt batch F ([#566](https://github.com/anatolykoptev/ox-say/issues/566)) ([d3d57b5](https://github.com/anatolykoptev/ox-say/commit/d3d57b54f47e4794537128e050c0019794bb6549))
* tech-debt batch G ([#578](https://github.com/anatolykoptev/ox-say/issues/578)) ([46582d2](https://github.com/anatolykoptev/ox-say/commit/46582d26aa86a9a809ccfeff6a32fc22484e1666))
* tech-debt batch H ([#580](https://github.com/anatolykoptev/ox-say/issues/580)) ([3a4b0b9](https://github.com/anatolykoptev/ox-say/commit/3a4b0b9bfebd177010d66c229ff1cb8162a6bb50))
* tech-debt batch J ([#581](https://github.com/anatolykoptev/ox-say/issues/581)) ([3a42788](https://github.com/anatolykoptev/ox-say/commit/3a427889dc7aac9a5c626130f07a29c94d11a521))
* tech-debt batch K ([#569](https://github.com/anatolykoptev/ox-say/issues/569)) ([9c12c1f](https://github.com/anatolykoptev/ox-say/commit/9c12c1fbe777d5336ed4a75e40cc7c912ea2d872))
* tech-debt batch L ([#577](https://github.com/anatolykoptev/ox-say/issues/577)) ([9669a27](https://github.com/anatolykoptev/ox-say/commit/9669a27390ed05774fd5fe4a48da17c2c54041ea))

## [0.1.32](https://github.com/anatolykoptev/ox-say/compare/v0.1.31...v0.1.32) (2026-11-14)


### Added

* learning glossary — heard → meant pairs applied after recognition ([#556](https://github.com/anatolykoptev/ox-say/issues/556)) ([835f218](https://github.com/anatolykoptev/ox-say/commit/835f218538808c57f0009adf2ba60828a813ba95))


### Fixed

* **meetings:** warn when the notes folder syncs to iCloud ([#557](https://github.com/anatolykoptev/ox-say/issues/557)) ([22fdea9](https://github.com/anatolykoptev/ox-say/commit/22fdea9c4d75f2158f645ddcdff3a414ae849079))


### Documentation

* rewrite the README around what OxSay does for a person ([#550](https://github.com/anatolykoptev/ox-say/issues/550)) ([30b0eea](https://github.com/anatolykoptev/ox-say/commit/30b0eeaf47fd750c482c36da45474b3fbce633fb))

## [0.1.31](https://github.com/anatolykoptev/ox-say/compare/v0.1.30...v0.1.31) (2026-11-12)


### Added

* **daemon:** one large GPU engine at a time below 24 GB on Apple Silicon ([#504](https://github.com/anatolykoptev/ox-say/issues/504)) ([2594332](https://github.com/anatolykoptev/ox-say/commit/2594332999d34ddb1fb4817d2b5c6b615173919a))
* **meetings:** log each processing stage with its duration and why it waited ([#535](https://github.com/anatolykoptev/ox-say/issues/535)) ([70fa6b2](https://github.com/anatolykoptev/ox-say/commit/70fa6b2bcfa7d93af38c55325d88f720978e48d3))
* **notes:** a choice of notes model — 9B by default, 4B as the lighter fallback, the uncensored 27B where it fits ([#512](https://github.com/anatolykoptev/ox-say/issues/512)) ([f37a211](https://github.com/anatolykoptev/ox-say/commit/f37a211707e0da11e91402eace147603ef1f6c33))
* **notes:** say when the uncensored model is gone from its host, and check an own model really loads ([#516](https://github.com/anatolykoptev/ox-say/issues/516)) ([d5f6b34](https://github.com/anatolykoptev/ox-say/commit/d5f6b34d9fcc98c66ea83d986de3ab944ab6f416))
* **transcribe:** the Расшифровка section — drop a file, copy text, save subtitles (window Task 20) ([#536](https://github.com/anatolykoptev/ox-say/issues/536)) ([93eb79a](https://github.com/anatolykoptev/ox-say/commit/93eb79acdd05fc4f5cd18d5d7e5c431bc31811e5))
* **voiceover:** phrases with mood and variants, New reel preset, open a document in the editor (window Task 16) ([#502](https://github.com/anatolykoptev/ox-say/issues/502)) ([807ee68](https://github.com/anatolykoptev/ox-say/commit/807ee68807df2abe111a58d4b1836434f988e541))
* **voiceover:** stop, continue, resume and finish live in the window; finished voiceovers notify (window Task 18) ([#511](https://github.com/anatolykoptev/ox-say/issues/511)) ([45a795b](https://github.com/anatolykoptev/ox-say/commit/45a795bcac5d21c3b3c6eacccc5fb1e3b93b4609))
* **voiceover:** studio-voice projects in the Озвучка list with progress and a finished track (window Task 15) ([#497](https://github.com/anatolykoptev/ox-say/issues/497)) ([aa48fb4](https://github.com/anatolykoptev/ox-say/commit/aa48fb444b6e3300ddf8a305211a972e37e71908))
* **voiceover:** the Advanced voice panel with only the controls that change the sound (window Task 17) ([#505](https://github.com/anatolykoptev/ox-say/issues/505)) ([a70e082](https://github.com/anatolykoptev/ox-say/commit/a70e0828ed849e44ca2a85b7470c1781cec8fd26))


### Fixed

* **install:** updates no longer fail on read-only licence files; get.sh unsticks 0.1.29 users ([#506](https://github.com/anatolykoptev/ox-say/issues/506)) ([23d5525](https://github.com/anatolykoptev/ox-say/commit/23d552540b5560cb845935a359ae2fb926268b1a))
* **meetings:** the recording plate and prompt are always visible, an answered prompt always records, a red icon while recording ([#529](https://github.com/anatolykoptev/ox-say/issues/529)) ([9cbca50](https://github.com/anatolykoptev/ox-say/commit/9cbca50b38b5f2e1c2a1ff5ace250f500e506312))
* **notes:** an action goes to the person asked, with the words that show it; a point is decided or open, never both ([#533](https://github.com/anatolykoptev/ox-say/issues/533)) ([e9b7920](https://github.com/anatolykoptev/ox-say/commit/e9b7920d7185579378527e69f10a958dd3c14f3f))
* **notes:** bound prompts by estimated tokens so Chinese, Japanese and Korean meetings fit the context ([#544](https://github.com/anatolykoptev/ox-say/issues/544)) ([8662fcd](https://github.com/anatolykoptev/ox-say/commit/8662fcdad463fe21175ac05233bfada4a7ee0d0e))
* **notes:** leave GPU room — derived context, q8 KV, llama.cpp fits the model against the whole system, OOM retry ([#539](https://github.com/anatolykoptev/ox-say/issues/539)) ([777c3b9](https://github.com/anatolykoptev/ox-say/commit/777c3b900b89f3b9fe674779745157bddcd1ebbb))
* **notes:** size the answer caps to what the 9B writes; bound the reduce answer ([#551](https://github.com/anatolykoptev/ox-say/issues/551)) ([a04ab85](https://github.com/anatolykoptev/ox-say/commit/a04ab855d7bcc24d915ca278bb13b0aeef50232a))
* **notes:** split a capped chunk instead of retrying it; free idle voices for the 9B; honest fit label ([#547](https://github.com/anatolykoptev/ox-say/issues/547)) ([ebea34f](https://github.com/anatolykoptev/ox-say/commit/ebea34fb5321351600d74c48db0e021ceafeb5f4))
* **notes:** the 9B needs 24 GB, so a 16 GB Mac keeps room for the call and defaults to the 4B ([#538](https://github.com/anatolykoptev/ox-say/issues/538)) ([be932f0](https://github.com/anatolykoptev/ox-say/commit/be932f00d103b7e9585d231f5dd41194865a5ba0))

## [0.1.30](https://github.com/anatolykoptev/ox-say/compare/v0.1.29...v0.1.30) (2026-11-07)


### Added

* **app:** raise the macOS floor to 14.2 (native-UI N1) ([#446](https://github.com/anatolykoptev/ox-say/issues/446)) ([b86c942](https://github.com/anatolykoptev/ox-say/commit/b86c942034a67cf885243ae320a083da14087b05))
* **clean:** build, package and install ox-clean (arm64 + Intel); CI job and release assertions ([#477](https://github.com/anatolykoptev/ox-say/issues/477)) ([1533cca](https://github.com/anatolykoptev/ox-say/commit/1533cca511090cc98245de8c5cbf6952066b9d47))
* **clean:** fetch the voice-cleanup model set, pinned and marker-checked ([#455](https://github.com/anatolykoptev/ox-say/issues/455)) ([a0412a6](https://github.com/anatolykoptev/ox-say/commit/a0412a6dfb26b09613ce2d7788dccbfe0ec24630))
* **clean:** Kaldi fbank with deltas, checked against torchaudio ([#461](https://github.com/anatolykoptev/ox-say/issues/461)) ([f1f6ec1](https://github.com/anatolykoptev/ox-say/commit/f1f6ec1ed61a62be118631c5ef578959343df132))
* **clean:** MossFormer2_SE_48K Core ML converter and model documents ([#444](https://github.com/anatolykoptev/ox-say/issues/444)) ([3540574](https://github.com/anatolykoptev/ox-say/commit/35405748e0f22a8813cb7cb30410aca5b0b779c9))
* **clean:** ox-clean core -- pins, platform gate, arguments, streaming WAV I/O ([#458](https://github.com/anatolykoptev/ox-say/issues/458)) ([e4d95da](https://github.com/anatolykoptev/ox-say/commit/e4d95da1dde9706e032055ad35249e9d75f174fe))
* **clean:** STFT and iSTFT on Accelerate, checked against torch ([#465](https://github.com/anatolykoptev/ox-say/issues/465)) ([bb5e187](https://github.com/anatolykoptev/ox-say/commit/bb5e18783aa9577e740d3e8a179b5e7b6172ca5b))
* **clean:** the 20 s / 15 s chunker with end-aligned tail, tiled short clips and 50 ms crossfades ([#468](https://github.com/anatolykoptev/ox-say/issues/468)) ([479f2f1](https://github.com/anatolykoptev/ox-say/commit/479f2f1b1128624fe9c454ab83ee596b4f4d0a5b))
* **clean:** the Core ML mask model and the windowed cleaning pipeline ([#471](https://github.com/anatolykoptev/ox-say/issues/471)) ([b77b1a7](https://github.com/anatolykoptev/ox-say/commit/b77b1a748aa3b0fd9f4aaa33077e47004db524c4))
* **clean:** the ox-clean helper -- CLI contract, build script and speed probe ([#473](https://github.com/anatolykoptev/ox-say/issues/473)) ([9898924](https://github.com/anatolykoptev/ox-say/commit/9898924201c444aa3a48a767eab04c76cd1548a1))
* **daemon:** diar engine switch, per-engine readiness and the 6 h Nemotron cap ([#404](https://github.com/anatolykoptev/ox-say/issues/404)) ([7268ea4](https://github.com/anatolykoptev/ox-say/commit/7268ea4c60e8c985166b2269a7e5a82f0aa0c2c3))
* **daemon:** voice cleanup route, readiness, status and models row ([#481](https://github.com/anatolykoptev/ox-say/issues/481)) ([4b3eae1](https://github.com/anatolykoptev/ox-say/commit/4b3eae1285e062cbeda0983a04575f36a311751e))
* **diar:** fetch the Nemotron 3 Diarization fast128 model set ([#395](https://github.com/anatolykoptev/ox-say/issues/395)) ([f054c50](https://github.com/anatolykoptev/ox-say/commit/f054c50df3255a1b958345784c13f7340a369adb))
* **diar:** Nemotron 3 fast128 is the default speaker engine ([#407](https://github.com/anatolykoptev/ox-say/issues/407)) ([04dbb00](https://github.com/anatolykoptev/ox-say/commit/04dbb00afa419a8f8945e6e38288ab3b30d74efe))
* **diar:** Nemotron timeline and mapped PCM source ([#396](https://github.com/anatolykoptev/ox-say/issues/396)) ([e47a589](https://github.com/anatolykoptev/ox-say/commit/e47a589208960bbd800f2b936b2bccbeb68e7bfb))
* **diar:** ox-diar --engine nemotron (fast128 on the Neural Engine), off by default ([#398](https://github.com/anatolykoptev/ox-say/issues/398)) ([1d38380](https://github.com/anatolykoptev/ox-say/commit/1d383802d5ac241cb5161a5d22e4792ee041e620))
* **dictation:** voice library model ([#425](https://github.com/anatolykoptev/ox-say/issues/425)) ([95e63a0](https://github.com/anatolykoptev/ox-say/commit/95e63a0521a9cf3376d03fd8eaf943e7baf0167c))
* **mcp:** the voice_clean tool ([#484](https://github.com/anatolykoptev/ox-say/issues/484)) ([09b4b92](https://github.com/anatolykoptev/ox-say/commit/09b4b9293c2704396e49489ca7176e36b3d8d857))
* **models:** list the models and remove an optional one ([#419](https://github.com/anatolykoptev/ox-say/issues/419)) ([4d5703d](https://github.com/anatolykoptev/ox-say/commit/4d5703de1858aea467afb1564763e5962ffa5168))
* **produce:** bulk chunk view and loudness in the delivery batch ([#417](https://github.com/anatolykoptev/ox-say/issues/417)) ([af7855e](https://github.com/anatolykoptev/ox-say/commit/af7855e70c44258a0be6a0fa55816fd54c8e3952))
* **produce:** chunk client and phrase-script rules for the voiceover section ([#429](https://github.com/anatolykoptev/ox-say/issues/429)) ([c61959e](https://github.com/anatolykoptev/ox-say/commit/c61959e53629c41efc728c7bd297c6e5732bf1fe))
* **produce:** optional loudness_lufs and inference_timesteps on create ([#410](https://github.com/anatolykoptev/ox-say/issues/410)) ([62b5774](https://github.com/anatolykoptev/ox-say/commit/62b5774fef6a14110882dfa6b6e3db4f660c1ed3))
* **transcripts:** keep file transcripts in the daemon (store and routes) ([#413](https://github.com/anatolykoptev/ox-say/issues/413)) ([aada8d2](https://github.com/anatolykoptev/ox-say/commit/aada8d2fa390b26749762442450cde88199cb20a))
* **voiceclean:** the ffmpeg orchestration of voice cleanup, ported from voice-clean ([#463](https://github.com/anatolykoptev/ox-say/issues/463)) ([5d5bb13](https://github.com/anatolykoptev/ox-say/commit/5d5bb13f7956290838342e34acefafd6c6087e0c))
* **voiceover:** per-engine control matrix, page states and first-run sample ([#487](https://github.com/anatolykoptev/ox-say/issues/487)) ([40b0a6c](https://github.com/anatolykoptev/ox-say/commit/40b0a6cd5c9955dafcae050d595ae19d81136a38))
* **voiceover:** the Озвучка page on the fast voice (window Task 14) ([#489](https://github.com/anatolykoptev/ox-say/issues/489)) ([05ef8b9](https://github.com/anatolykoptev/ox-say/commit/05ef8b9ead8921467b6ad87c3e6c05afedc29da5))
* **voices:** add a voice from an audio file ([#434](https://github.com/anatolykoptev/ox-say/issues/434)) ([394df7a](https://github.com/anatolykoptev/ox-say/commit/394df7ad840a3d69607282c8d8854e2677ef89c5))
* **voices:** describe a voice in words, in the window (replaces the Create-a-Voice alerts) ([#432](https://github.com/anatolykoptev/ox-say/issues/432)) ([5e2a2ae](https://github.com/anatolykoptev/ox-say/commit/5e2a2ae1cbf652c3cc58f360d850ccc50281a9cf))
* **voices:** optional display label and source on a voice ([#405](https://github.com/anatolykoptev/ox-say/issues/405)) ([4377c7b](https://github.com/anatolykoptev/ox-say/commit/4377c7ba3a7445f3e165964af7ed660b9b160056))
* **voices:** record your own voice in the window ([#438](https://github.com/anatolykoptev/ox-say/issues/438)) ([6fdab95](https://github.com/anatolykoptev/ox-say/commit/6fdab95d51c6ee6d880d1f261731be0b129621cd))
* **voices:** the Voices page lists, previews, renames and deletes voices ([#430](https://github.com/anatolykoptev/ox-say/issues/430)) ([52a4a96](https://github.com/anatolykoptev/ox-say/commit/52a4a96f8d68b0b69d644858b8e2f0a0e0c0c0a8))
* **window:** .searchable replaces the hand-built search field (native-UI N3) ([#451](https://github.com/anatolykoptev/ox-say/issues/451)) ([3e3c1fa](https://github.com/anatolykoptev/ox-say/commit/3e3c1fa5390c2b0f69390a2ca3ca982b64686020))
* **window:** ContentUnavailableView replaces the hand-built empty states (native-UI N2) ([#448](https://github.com/anatolykoptev/ox-say/issues/448)) ([589bbd4](https://github.com/anatolykoptev/ox-say/commit/589bbd44d2f046c2c268e90a79b25ada2ef8bd88))
* **window:** final sections behind live flags and the Advanced switch ([#414](https://github.com/anatolykoptev/ox-say/issues/414)) ([eb694e1](https://github.com/anatolykoptev/ox-say/commit/eb694e17f3523267fcfe9f0c504a095b69e53b86))
* **window:** IconButton, SidePanel and MotionPolicy for the new pages ([#421](https://github.com/anatolykoptev/ox-say/issues/421)) ([b79de55](https://github.com/anatolykoptev/ox-say/commit/b79de554b91af8b101e70ae8475fd856083ed49a))
* **window:** Meetings list and meeting in a native split view (native-UI N2b) ([#453](https://github.com/anatolykoptev/ox-say/issues/453)) ([58966f7](https://github.com/anatolykoptev/ox-say/commit/58966f7e869663ae21c80a75764846cd5f09c818))
* **window:** Open OxSay always shows the window; routes, restoration, reopen ([#393](https://github.com/anatolykoptev/ox-say/issues/393)) ([a1a3639](https://github.com/anatolykoptev/ox-say/commit/a1a363983164986b27bc356fd8384dacc6c730e5))
* **window:** Settings is a real sidebar row with the system highlight (native-UI N4) ([#459](https://github.com/anatolykoptev/ox-say/issues/459)) ([044bb88](https://github.com/anatolykoptev/ox-say/commit/044bb883a6327b682dcbf35f72b34a571d43368d))


### Fixed

* **daemon:** bound the Intel speech wait on a cleanup lease to 10 s ([#482](https://github.com/anatolykoptev/ox-say/issues/482)) ([#485](https://github.com/anatolykoptev/ox-say/issues/485)) ([e32b46d](https://github.com/anatolykoptev/ox-say/commit/e32b46d1c61e5f481a5f17c57e4468e151472562))
* **dictation:** serialise JSON request bodies with sorted keys ([#467](https://github.com/anatolykoptev/ox-say/issues/467)) ([#475](https://github.com/anatolykoptev/ox-say/issues/475)) ([b9a63c3](https://github.com/anatolykoptev/ox-say/commit/b9a63c3d205b123b96776727ffde8dd35a2ee2be))
* **meeting:** join a minor cluster by time when the engine gives no embeddings ([#399](https://github.com/anatolykoptev/ox-say/issues/399)) ([e261fa9](https://github.com/anatolykoptev/ox-say/commit/e261fa97906f997de3658a849b6dd889c51c5005))
* **produce:** a failed publish restores the previous output set ([#426](https://github.com/anatolykoptev/ox-say/issues/426)) ([fbafa8e](https://github.com/anatolykoptev/ox-say/commit/fbafa8e4c553ad4c83e5f87b39c67692b600a57f))
* **release:** pre-0.1.30 hardening — real-model gate, pinned model URLs, exFAT publish, engine signature check ([#496](https://github.com/anatolykoptev/ox-say/issues/496)) ([6205561](https://github.com/anatolykoptev/ox-say/commit/6205561499251c156979e475223f6d4f26948c89))
* **shots:** sheet scenes render the real main window with the sheet attached ([#436](https://github.com/anatolykoptev/ox-say/issues/436)) ([ffbb45a](https://github.com/anatolykoptev/ox-say/commit/ffbb45acc8d6bdb7bc44c552c18b373d967912e7))
* **voiceclean:** QuickTime chapter tracks ride -map_chapters; sweep stale scratch at serve ([#486](https://github.com/anatolykoptev/ox-say/issues/486)) ([14cbb36](https://github.com/anatolykoptev/ox-say/commit/14cbb363f35f77b00699e21711f665fb18eaed54))
* **voiceclean:** refuse to publish a file whose A/V lag is unverified or still off ([#469](https://github.com/anatolykoptev/ox-say/issues/469)) ([#470](https://github.com/anatolykoptev/ox-say/issues/470)) ([bff48b2](https://github.com/anatolykoptev/ox-say/commit/bff48b20b763829f6ae37127bb0f99f63ef1e458))
* **voices:** notice_code, so the app says what really happened ([#439](https://github.com/anatolykoptev/ox-say/issues/439)) ([#445](https://github.com/anatolykoptev/ox-say/issues/445)) ([e2624fc](https://github.com/anatolykoptev/ox-say/commit/e2624fc9150646d597e7f873a93f40eb12ea179e))
* **window:** refresh after System Settings, and read a detail once ([#423](https://github.com/anatolykoptev/ox-say/issues/423)) ([b525fab](https://github.com/anatolykoptev/ox-say/commit/b525fabcdd4c68710be9517abb61a777c82ecfcd))


### Documentation

* **clean:** provenance of the MossFormer2 bytes built from the merge commit ([#450](https://github.com/anatolykoptev/ox-say/issues/450)) ([f053579](https://github.com/anatolykoptev/ox-say/commit/f0535792024cf4f6e2ef916212933cb37eb4cafd))
* **readme:** bring the README up to v0.1.29 (meetings, installer, Intel figures, re-decode, licences) ([#391](https://github.com/anatolykoptev/ox-say/issues/391)) ([63382d1](https://github.com/anatolykoptev/ox-say/commit/63382d1cb006fda5843a277f6e174311b49a82cd))

## [0.1.29](https://github.com/anatolykoptev/ox-say/compare/v0.1.28...v0.1.29) (2026-10-30)


### Added

* **app:** main window wired to meetings, settings and dictation data ([#269](https://github.com/anatolykoptev/ox-say/issues/269)) ([11a4711](https://github.com/anatolykoptev/ox-say/commit/11a47113d0a1fc1935154180e3805dad04fd1dbd))
* **app:** name, merge and split meeting speakers; say why there are none ([#259](https://github.com/anatolykoptev/ox-say/issues/259)) ([c459f38](https://github.com/anatolykoptev/ox-say/commit/c459f3880bb6337be6874573bf56a7c9c9655209))
* **app:** read the selection in Chromium/Electron apps over AX before falling back to copy ([#220](https://github.com/anatolykoptev/ox-say/issues/220)) ([#365](https://github.com/anatolykoptev/ox-say/issues/365)) ([5a3b05e](https://github.com/anatolykoptev/ox-say/commit/5a3b05ed3c6a706f22fe2cea2796af2e29c727a6))
* **app:** search meetings, find in a transcript, play from a line ([#271](https://github.com/anatolykoptev/ox-say/issues/271)) ([2762a63](https://github.com/anatolykoptev/ox-say/commit/2762a6339b2fa5e86d541d0300ab20320a1d2ae3))
* **config:** notes engine settings (ox-llm binary, model, port, idle stop) ([#242](https://github.com/anatolykoptev/ox-say/issues/242)) ([4b9c28c](https://github.com/anatolykoptev/ox-say/commit/4b9c28c91ff8703f7e314b4db0797904c22713a0))
* **daemon:** meeting HTTP routes and MCP tools ([#250](https://github.com/anatolykoptev/ox-say/issues/250)) ([4e69781](https://github.com/anatolykoptev/ox-say/commit/4e6978133c8623e1986aafe906e78a67a778d4af))
* **daemon:** meeting search, title rename, mixed audio stream ([#267](https://github.com/anatolykoptev/ox-say/issues/267)) ([b01d379](https://github.com/anatolykoptev/ox-say/commit/b01d3790dce8611ae2758ed31281f225cce1bbcd))
* **daemon:** notes engine supervisor, meeting runner and model download ([#246](https://github.com/anatolykoptev/ox-say/issues/246)) ([cd8439e](https://github.com/anatolykoptev/ox-say/commit/cd8439ed44bbbd5a3b90141c27938c498883ee30))
* **daemon:** run ox-diar for meeting voices; speakers over HTTP and MCP ([#257](https://github.com/anatolykoptev/ox-say/issues/257)) ([78f8ac3](https://github.com/anatolykoptev/ox-say/commit/78f8ac3d55d45d8a8a756b4f0287fa2abfde1c45))
* **dictation:** call detection and the meeting auto start/stop debounce ([#234](https://github.com/anatolykoptev/ox-say/issues/234)) ([1548a65](https://github.com/anatolykoptev/ox-say/commit/1548a651f120a491ae608bd308ae178f1c110dc7))
* **dictation:** call watcher, recording badge, notifier and 16 kHz converter ([#248](https://github.com/anatolykoptev/ox-say/issues/248)) ([564ec2d](https://github.com/anatolykoptev/ox-say/commit/564ec2d68d41df5bf0b067d4fdaf665d19408451))
* **dictation:** Lower All Sound is the default sound mode ([#264](https://github.com/anatolykoptev/ox-say/issues/264)) ([d8813cc](https://github.com/anatolykoptev/ox-say/commit/d8813ccb1499318c774d1a5effa319aca4b1f3e5))
* **dictation:** meeting menu, notes export, channel writer and recording-is-work ([#245](https://github.com/anatolykoptev/ox-say/issues/245)) ([545d1eb](https://github.com/anatolykoptev/ox-say/commit/545d1ebba911707e9cc2320c4d5ccf6b4edc9dc7))
* **dictation:** meeting models, daemon status notes block and client calls ([#231](https://github.com/anatolykoptev/ox-say/issues/231)) ([3000f37](https://github.com/anatolykoptev/ox-say/commit/3000f377050cf3ea4365af579ed1bc49b54ee767))
* **dictation:** meeting settings and localized strings ([#226](https://github.com/anatolykoptev/ox-say/issues/226)) ([5f34771](https://github.com/anatolykoptev/ox-say/commit/5f3477124182bbb3867d2cba323d1aecb5b2a1d9))
* **dictation:** permission prompt text for system audio recording and the browser tab ([#240](https://github.com/anatolykoptev/ox-say/issues/240)) ([c449d1f](https://github.com/anatolykoptev/ox-say/commit/c449d1f15ac4e73029435aa63afaf905c94972af))
* **dictation:** record a meeting from the menu (two channels, transcript, notes) ([#261](https://github.com/anatolykoptev/ox-say/issues/261)) ([2e38587](https://github.com/anatolykoptev/ox-say/commit/2e38587c312450355072af1d3b2bdfd0e28eeed3))
* **engine:** ox-diar, far-side speaker diarization on FluidAudio ([#253](https://github.com/anatolykoptev/ox-say/issues/253)) ([da641f5](https://github.com/anatolykoptev/ox-say/commit/da641f5678f533ebf78d2029364988a06ddf40ff))
* **engine:** ox-llm (llama.cpp llama-server) in the engine build, installer and package ([#230](https://github.com/anatolykoptev/ox-say/issues/230)) ([182f37d](https://github.com/anatolykoptev/ox-say/commit/182f37d0e894fe543d9107ecf1e5c31a7b6bd648))
* **engine:** precompiled Metal library for ox-llm ([#236](https://github.com/anatolykoptev/ox-say/issues/236)) ([e6c3edb](https://github.com/anatolykoptev/ox-say/commit/e6c3edb465d146a2291b7ddd9a2576b9c6d27946))
* **engine:** re-decode cut streamed sessions at /finish for short dictations ([#88](https://github.com/anatolykoptev/ox-say/issues/88)) ([#377](https://github.com/anatolykoptev/ox-say/issues/377)) ([990c9ea](https://github.com/anatolykoptev/ox-say/commit/990c9eaf8c96c2484f84a8451d85ed87e8f7de77))
* **meeting:** ask before recording a call that may be gone; ask before voices Try Again remakes names and notes ([#373](https://github.com/anatolykoptev/ox-say/issues/373)) ([2dc96d8](https://github.com/anatolykoptev/ox-say/commit/2dc96d8da7f9171d19e9941ae9e4c6b49ffcb3f5))
* **meeting:** far-side voices, the speaker rule, renames and voices retry ([#254](https://github.com/anatolykoptev/ox-say/issues/254)) ([0cb2a57](https://github.com/anatolykoptev/ox-say/commit/0cb2a57ca17716b23b41829ea3aeb775bebc9bbb))
* **meeting:** meeting store, channel merge and the speakers echo gate ([#228](https://github.com/anatolykoptev/ox-say/issues/228)) ([adac0f9](https://github.com/anatolykoptev/ox-say/commit/adac0f97e4a545f60c1bbeaa4da7baf2fbd53c52))
* **meeting:** meetings on by default, asking "Record this call?"; Ask / Record automatically / Off ([#341](https://github.com/anatolykoptev/ox-say/issues/341)) ([2d3b03e](https://github.com/anatolykoptev/ox-say/commit/2d3b03e15111cac89b036b50243d1b68944ab2a1))
* **meeting:** per-chunk structured notes with dedupe in code ([#233](https://github.com/anatolykoptev/ox-say/issues/233)) ([ed62147](https://github.com/anatolykoptev/ox-say/commit/ed621473710e7b53fc3bb61c549b30eebc9cb5e3))
* **meeting:** resumable transcription and notes runner, audio retention ([#239](https://github.com/anatolykoptev/ox-say/issues/239)) ([6d60377](https://github.com/anatolykoptev/ox-say/commit/6d60377c8076073516d3aa07a519cd772d4a5a29))
* **meetings:** say why a meeting, its notes or the model download failed, in en and ru ([#288](https://github.com/anatolykoptev/ox-say/issues/288)) ([dc72933](https://github.com/anatolykoptev/ox-say/commit/dc729337f65bc9bb71d81332584462081392a275))
* **meeting:** voices Try Again once diarization becomes available ([#339](https://github.com/anatolykoptev/ox-say/issues/339)) ([ce0c8db](https://github.com/anatolykoptev/ox-say/commit/ce0c8dbd5098620f634d5f228953bc9fdcb018fa))
* **models:** fetch-models --notes-only for the meeting-notes model ([#224](https://github.com/anatolykoptev/ox-say/issues/224)) ([caf44f5](https://github.com/anatolykoptev/ox-say/commit/caf44f5747c70b4ad2528ed754044d1ad3a5fdb4))
* **voices,pcm:** word-share and quietest-window helpers for meeting transcription ([#223](https://github.com/anatolykoptev/ox-say/issues/223)) ([634f96b](https://github.com/anatolykoptev/ox-say/commit/634f96b6d78daf3c6ff8df84eb34b99b084f7ac4))


### Fixed

* **app,daemon:** double-runaway sentence, big CP1251 guessed on a sample, linear PDF join, tap recovery in Core; curl 23 not disk_full ([#354](https://github.com/anatolykoptev/ox-say/issues/354)) ([2f6f155](https://github.com/anatolykoptev/ox-say/commit/2f6f155f588c639327005aeafab22b1f1f482f31))
* **app,daemon:** failed voices kind served as voices_retryable; synthetic ⌘V/⌘C carry their letter ([#340](https://github.com/anatolykoptev/ox-say/issues/340), [#58](https://github.com/anatolykoptev/ox-say/issues/58)) ([#352](https://github.com/anatolykoptev/ox-say/issues/352)) ([4d5d177](https://github.com/anatolykoptev/ox-say/commit/4d5d177da5f98e5d8892dcecb8d310bdad556c7d))
* **app,installer:** the installer run has a ceiling and kills its whole tree; self-test calls are bounded ([#357](https://github.com/anatolykoptev/ox-say/issues/357)) ([3f3f47b](https://github.com/anatolykoptev/ox-say/commit/3f3f47bbdb0bbf4903ae038f62879125ceb604dc))
* **app:** dictation and speak errors in the user's language; the literal guard sees error text at a sink ([#351](https://github.com/anatolykoptev/ox-say/issues/351)) ([d943358](https://github.com/anatolykoptev/ox-say/commit/d9433585d4da5fd281d5c17f7d98202eedd816d0))
* **app:** duplicate speaker names, save/badge seams, follow-ups of [#383](https://github.com/anatolykoptev/ox-say/issues/383) ([#387](https://github.com/anatolykoptev/ox-say/issues/387)) ([3316831](https://github.com/anatolykoptev/ox-say/commit/3316831e8805f24c3439816cee50e866856a240d))
* **app:** follow-ups of [#371](https://github.com/anatolykoptev/ox-say/issues/371) [#372](https://github.com/anatolykoptev/ox-say/issues/372) [#374](https://github.com/anatolykoptev/ox-say/issues/374) ([#383](https://github.com/anatolykoptev/ox-say/issues/383)) ([08177e0](https://github.com/anatolykoptev/ox-say/commit/08177e05c31b6cecb934f3225d7b99dacfc66f42))
* **app:** localized notices, late live text gate, per-device duck records, bounded clipboard read, Swift 6 warnings ([#312](https://github.com/anatolykoptev/ox-say/issues/312)) ([fad1caa](https://github.com/anatolykoptev/ox-say/commit/fad1caa0718ebf80beab08804cb9584938971c51))
* **app:** meeting logs keep daemon words private; synthetic keys behaviour-tested; badge follows display changes; snap resize through the animator ([#358](https://github.com/anatolykoptev/ox-say/issues/358)) ([00f8755](https://github.com/anatolykoptev/ox-say/commit/00f875592c786ce11c25452be8e384f9f45cc9a3))
* **app:** meeting name caps and daemon pre-filter, explicit capture gate end, AX wake pause, ru copy ([#370](https://github.com/anatolykoptev/ox-say/issues/370)) ([a9a3172](https://github.com/anatolykoptev/ox-say/commit/a9a31728c40de51178532a44b67fd03a5e78be31))
* **app:** meeting names stop at the daemon's caps on a character boundary ([#252](https://github.com/anatolykoptev/ox-say/issues/252)) ([#360](https://github.com/anatolykoptev/ox-say/issues/360)) ([3d56123](https://github.com/anatolykoptev/ox-say/commit/3d5612381d31f93c24bf69227181568a3eb59696))
* **app:** no dictation or speak starts during an update's daemon restart; old per-app auto picks migrated once ([#355](https://github.com/anatolykoptev/ox-say/issues/355)) ([6599320](https://github.com/anatolykoptev/ox-say/commit/6599320461d83d1ae30bfbb9ea95d7cad94a2c75))
* **app:** per-task Studio pills, pill re-check after unlock, export cleanup, safe meeting ids, PDF chapter numbers ([#322](https://github.com/anatolykoptev/ox-say/issues/322)) ([6dc1026](https://github.com/anatolykoptev/ox-say/commit/6dc10266de3b0ac2a0c209251e1cfb5c983c45b9))
* **app:** pill begin/end helper, no tccutil wait on main, notice time scaled to its length ([#304](https://github.com/anatolykoptev/ox-say/issues/304)) ([6e45faa](https://github.com/anatolykoptev/ox-say/commit/6e45faa7dea9c0ee155a90ca21020ca63f1464cc))
* **app:** remember a slow clipboard, recheck focus, updater timeout and stale-copy tail ([#317](https://github.com/anatolykoptev/ox-say/issues/317)) ([105c1d1](https://github.com/anatolykoptev/ox-say/commit/105c1d1315052150d0f53939155d28a766b18da5))
* **app:** share the slow-clipboard memory with speak-selection, recheck focus after a read, exit-28 wording ([#319](https://github.com/anatolykoptev/ox-say/issues/319)) ([#324](https://github.com/anatolykoptev/ox-say/issues/324)) ([2be27b8](https://github.com/anatolykoptev/ox-say/commit/2be27b8c5e70cfa49836c03948f675278de5cd47))
* **app:** Studio voiceover flow, status menu and notices in the user's language ([#333](https://github.com/anatolykoptev/ox-say/issues/333)) ([#335](https://github.com/anatolykoptev/ox-say/issues/335)) ([f2a0d8a](https://github.com/anatolykoptev/ox-say/commit/f2a0d8ac65934ccbe6272ce0ed050d69230074a4))
* **app:** update, install and Create a Voice in the user's language; client design cap by spoken duration ([#332](https://github.com/anatolykoptev/ox-say/issues/332)) ([552fa41](https://github.com/anatolykoptev/ox-say/commit/552fa41b2c310f3ab3063c492f64b8f7f944cc87))
* **config,daemon,engine:** expose all engine paths in /status, name STT GPU values, drop test-only lease waits, README rows ([#307](https://github.com/anatolykoptev/ox-say/issues/307)) ([c6b84fe](https://github.com/anatolykoptev/ox-say/commit/c6b84fee68ed43f95e032b013a66ba110c08ca21))
* **daemon,bench:** voxcpm2 engine errors never show a path, paren guard sees through format chars; bench pins from the build stamp ([#350](https://github.com/anatolykoptev/ox-say/issues/350)) ([9ae1174](https://github.com/anatolykoptev/ox-say/commit/9ae1174db6041def5087c34ed016ae009c63d8bf))
* **daemon,engine,align:** a wedged interactive speak ends at a ceiling; Linux start token has the boot id; ox-align checks the WAV first ([#353](https://github.com/anatolykoptev/ox-say/issues/353)) ([29ed6df](https://github.com/anatolykoptev/ox-say/commit/29ed6df9f42944692ab49c16393485a685cab392))
* **daemon:** Go daemon nits - digit budget, log label, style lead, level codec, send-stamp pin, bench pidDir, ticker orphan ([#369](https://github.com/anatolykoptev/ox-say/issues/369)) ([15657e0](https://github.com/anatolykoptev/ox-say/commit/15657e077b3a641c95d61f10f23dc06a45f03f57))
* **daemon:** NFC search, .part.lock cleanup, warned pruning, store and echo-gate nits ([#298](https://github.com/anatolykoptev/ox-say/issues/298)) ([df09869](https://github.com/anatolykoptev/ox-say/commit/df09869a93a3404bec274399f8fa9eb6ff2b51da))
* **daemon:** plain notes snippets, short-word surname cut, Metal env for notes, voices repair fsync ([#318](https://github.com/anatolykoptev/ox-say/issues/318)) ([bf452d3](https://github.com/anatolykoptev/ox-say/commit/bf452d3ac4d4f0634faa5a3c69e7e356c5d475a7))
* **daemon:** refuse cross-site reads on every route; race-safe rename; tombstone clock fallback ([#276](https://github.com/anatolykoptev/ox-say/issues/276)) ([21146e8](https://github.com/anatolykoptev/ox-say/commit/21146e8617f63a8bc8b2718b18fddbf478bf7866))
* **dictation:** fall back to the other hotkey when the planned one is taken ([#283](https://github.com/anatolykoptev/ox-say/issues/283)) ([c343a14](https://github.com/anatolykoptev/ox-say/commit/c343a14732b5807c40530ef6b2d5af61452290c2))
* **dictation:** Lower All Sound pauses music when the output refuses the volume write ([#274](https://github.com/anatolykoptev/ox-say/issues/274)) ([3c495d3](https://github.com/anatolykoptev/ox-say/commit/3c495d36750dd35c627dd99f70106cf7ad093521))
* **duck:** keep partial restores owed, recover non-default devices, delay busy beep ([#300](https://github.com/anatolykoptev/ox-say/issues/300)) ([a377561](https://github.com/anatolykoptev/ox-say/commit/a37756195bf2f0ebfbeb1ca1e4f27de6c6523bae))
* **engine,daemon,meeting:** Shutdown waits for start attempts (flake [#347](https://github.com/anatolykoptev/ox-say/issues/347)); stray paths after markup; no dead Try Again ([#349](https://github.com/anatolykoptev/ox-say/issues/349)) ([3f7da4c](https://github.com/anatolykoptev/ox-say/commit/3f7da4ccc2798475b3912ca2a7d49d8c3a2a936d))
* **engine:** a speak queued behind a wedged voice child no longer blocks its recycle; cancel during the kill ([#343](https://github.com/anatolykoptev/ox-say/issues/343)) ([e481a8e](https://github.com/anatolykoptev/ox-say/commit/e481a8e8c158808862b99f490a9d6f70afce636e))
* **engine:** cap audiocpp prompt_audio at the voice_ref 5 MiB; correct the loopback-guard note ([#137](https://github.com/anatolykoptev/ox-say/issues/137)) ([#364](https://github.com/anatolykoptev/ox-say/issues/364)) ([3966039](https://github.com/anatolykoptev/ox-say/commit/39660392dfc4a302f4c77b08c565dbdf6e945adf))
* **engine:** fetch the pinned ggml submodule from our fork ([#375](https://github.com/anatolykoptev/ox-say/issues/375)) ([86a3b15](https://github.com/anatolykoptev/ox-say/commit/86a3b1595a759ecb9f33b52dc0183e361b71cf3c))
* **engine:** follow-ups of [#366](https://github.com/anatolykoptev/ox-say/issues/366) [#376](https://github.com/anatolykoptev/ox-say/issues/376) [#378](https://github.com/anatolykoptev/ox-say/issues/378) [#381](https://github.com/anatolykoptev/ox-say/issues/381) ([#382](https://github.com/anatolykoptev/ox-say/issues/382)) ([f9b4e3d](https://github.com/anatolykoptev/ox-say/commit/f9b4e3dcc08e5bb1e34e57e569b25be65e681782))
* **engine:** gate ox-align's padded WAV layout and the file path in CI; cap voice_ref paths in audiocpp ([#363](https://github.com/anatolykoptev/ox-say/issues/363), [#366](https://github.com/anatolykoptev/ox-say/issues/366)) ([#368](https://github.com/anatolykoptev/ox-say/issues/368)) ([3699ef9](https://github.com/anatolykoptev/ox-say/commit/3699ef9779b8533d81e02970ae1355b7d891edf8))
* **engine:** make pidfile remove atomic against the next start's write ([#331](https://github.com/anatolykoptev/ox-say/issues/331)) ([b292478](https://github.com/anatolykoptev/ox-say/commit/b2924787b3210c055835032e626046fc172d8517))
* **engine:** recycle a wedged voice child after a render deadline; keep interactive speak at full QoS during a render ([#156](https://github.com/anatolykoptev/ox-say/issues/156).7, [#156](https://github.com/anatolykoptev/ox-say/issues/156).12b) ([#336](https://github.com/anatolykoptev/ox-say/issues/336)) ([5139c05](https://github.com/anatolykoptev/ox-say/commit/5139c057b668145c37506be596ed5927008a9694))
* **engine:** stt segmenter reaches back over the warm run before an onset ([#379](https://github.com/anatolykoptev/ox-say/issues/379)) ([#380](https://github.com/anatolykoptev/ox-say/issues/380)) ([3543931](https://github.com/anatolykoptev/ox-say/commit/3543931515590cb61f3381a7d33d30ae81a035b9))
* **install:** resume big downloads from the .part, entitlement key count, staging and MCP checks ([#297](https://github.com/anatolykoptev/ox-say/issues/297)) ([d28b6b1](https://github.com/anatolykoptev/ox-say/commit/d28b6b17687f70a7161478e9e1012a0b898f89f2))
* **meeting:** keep a held speaker merge on a refused pick; tolerate unknown status and stray warnings; longer timeout for texts ([#260](https://github.com/anatolykoptev/ox-say/issues/260) [#231](https://github.com/anatolykoptev/ox-say/issues/231)) ([#282](https://github.com/anatolykoptev/ox-say/issues/282)) ([90385be](https://github.com/anatolykoptev/ox-say/commit/90385be309520112c684afe08e60f3f7ad380328))
* **meeting:** one owner per person across scripts; no raw HTML in notes and transcripts ([#273](https://github.com/anatolykoptev/ox-say/issues/273)) ([52d7575](https://github.com/anatolykoptev/ox-say/commit/52d7575f473204c0440c92a4fded52984f3b30b7))
* **meeting:** retention decides under the store lock; a finished meeting survives missing audio; one readiness probe per list ([#344](https://github.com/anatolykoptev/ox-say/issues/344)) ([299045b](https://github.com/anatolykoptev/ox-say/commit/299045b5b5f0c4084e664c59661001c468bd1835))
* **meetings:** daemon and store followups ([#243](https://github.com/anatolykoptev/ox-say/issues/243) [#244](https://github.com/anatolykoptev/ox-say/issues/244) [#252](https://github.com/anatolykoptev/ox-say/issues/252) [#256](https://github.com/anatolykoptev/ox-say/issues/256) [#258](https://github.com/anatolykoptev/ox-say/issues/258) [#260](https://github.com/anatolykoptev/ox-say/issues/260)) ([#262](https://github.com/anatolykoptev/ox-say/issues/262)) ([8141df0](https://github.com/anatolykoptev/ox-say/commit/8141df022a8ce4c09f46eef788eef4e49ca58c5d))
* **meetings:** recorder retry token, tap overlap and start off main, Don't-record vs Ask, no ghost rows ([#294](https://github.com/anatolykoptev/ox-say/issues/294)) ([be84dbf](https://github.com/anatolykoptev/ox-say/commit/be84dbfc49254133405825a01a72b8288033e584))
* **meeting:** the echo gate keeps the user's own talk-over turns ([#275](https://github.com/anatolykoptev/ox-say/issues/275)) ([28407b4](https://github.com/anatolykoptev/ox-say/commit/28407b4bc9342faab12faa31944f7b15eeaba47c))
* **notes:** bound the model check; at most two model loads per notes run, with the cause recorded ([#278](https://github.com/anatolykoptev/ox-say/issues/278)) ([7389a08](https://github.com/anatolykoptev/ox-say/commit/7389a082fbe7b3071a33fce2e6439b496c059f00))
* **notes:** model text can never become a link or image; surname rename in place ([#296](https://github.com/anatolykoptev/ox-say/issues/296)) ([768d105](https://github.com/anatolykoptev/ox-say/commit/768d10568db7018c1be9843d119505413ddd8ff0))
* **produce,voices:** permanent voice-read errors, path scrub, English numerals, initials, cold-start slack ([#321](https://github.com/anatolykoptev/ox-say/issues/321)) ([0ef208a](https://github.com/anatolykoptev/ox-say/commit/0ef208a3a48560a82c57467e257e811e4f43a03d))
* **produce:** English scripts keep digits, --timeout, WER/vscript/take/loudness/assembly/producer leftovers ([#311](https://github.com/anatolykoptev/ox-say/issues/311)) ([a2a2fd7](https://github.com/anatolykoptev/ox-say/commit/a2a2fd73829f266dd1734e8941551e4c7731409e))
* **produce:** strict no-clobber publish, loudness and producer status fixes, literal markdown in search snippets ([#327](https://github.com/anatolykoptev/ox-say/issues/327)) ([39a1976](https://github.com/anatolykoptev/ox-say/commit/39a19769740bec051a799e6cce4a00b473bbdcf5))
* **release,engine:** newest release commit, Allow on 405, ox-diar loader seam, doc notes ([#315](https://github.com/anatolykoptev/ox-say/issues/315)) ([4958b37](https://github.com/anatolykoptev/ox-say/commit/4958b37cb16de5ec49311f0f72eb6714cb1fcab9))
* **release:** stapler retry, stronger arm64 guard, fail-closed engine checks, one tag check ([#290](https://github.com/anatolykoptev/ox-say/issues/290)) ([0bfa484](https://github.com/anatolykoptev/ox-say/commit/0bfa484e6034471e21232dce47bdd93b9ebbd76d))
* **speak:** bound runaway generation, split long text instead of cutting it, default seed ([#285](https://github.com/anatolykoptev/ox-say/issues/285)) ([567b226](https://github.com/anatolykoptev/ox-say/commit/567b226eaba71f30a771e12ae8b4f0605416b59e))
* **speak:** never replace an iPhone copy with the speak hotkey's cmd-C ([#220](https://github.com/anatolykoptev/ox-say/issues/220)), harden the AX read ([#222](https://github.com/anatolykoptev/ox-say/issues/222)), gate the remote marker ([#158](https://github.com/anatolykoptev/ox-say/issues/158)) ([#291](https://github.com/anatolykoptev/ox-say/issues/291)) ([26ea13d](https://github.com/anatolykoptev/ox-say/commit/26ea13d9c5f1c2a0274f2f16e31fe7f27dd60160))
* **stt:** decode every chunk with comfort-noise edge context — Parakeet no longer drops speech ([#281](https://github.com/anatolykoptev/ox-say/issues/281)) ([395a22e](https://github.com/anatolykoptev/ox-say/commit/395a22ebb48354d2d785a85845142dfc1a0a9e3f))
* **stt:** re-decode at finish only when it fits a time budget ([#378](https://github.com/anatolykoptev/ox-say/issues/378)) ([#385](https://github.com/anatolykoptev/ox-say/issues/385)) ([4afa319](https://github.com/anatolykoptev/ox-say/commit/4afa319a5fb1cfb5036ed7ea4e37ff12e877e69d))
* **stt:** silent re-decode off at budget 0, drop dead skip-line branch, pin the zero-sum guard ([#386](https://github.com/anatolykoptev/ox-say/issues/386)) ([#389](https://github.com/anatolykoptev/ox-say/issues/389)) ([7c6e49b](https://github.com/anatolykoptev/ox-say/commit/7c6e49b7c423bd060a63f6c111100b4bd387a469))
* summary lines can't restyle notes, surname line breaks, seed mark strip, retry fits the deadline, installer nits ([#309](https://github.com/anatolykoptev/ox-say/issues/309)) ([de86650](https://github.com/anatolykoptev/ox-say/commit/de8665010cfc9d40c2fe9c9080e087af43e6f2b6))
* **updater:** bounded downloads with a stall guard; read the installed app; keep the install pill ([#287](https://github.com/anatolykoptev/ox-say/issues/287)) ([b30ec94](https://github.com/anatolykoptev/ox-say/commit/b30ec9454d2c927c1f3f72f445ad923a52d90903))
* **voices,daemon:** atomic voxcpm2 config, duration-aware design cap, scrubRoot names, SameWord fingerprint ([#326](https://github.com/anatolykoptev/ox-say/issues/326)) ([b1b9611](https://github.com/anatolykoptev/ox-say/commit/b1b9611929e6b9946e147e3e68667d37bbcde8e8))
* **voices:** cache the repair verdict; crash-safe repair test; healthy-voice fixtures ([#277](https://github.com/anatolykoptev/ox-say/issues/277)) ([72279cd](https://github.com/anatolykoptev/ox-say/commit/72279cda3fb776a20c8fdcdf1019629233931e09))
* **voices:** strict PATCH, forgiving model names, 502 without addresses, atomic and private voice design ([#308](https://github.com/anatolykoptev/ox-say/issues/308)) ([b031b00](https://github.com/anatolykoptev/ox-say/commit/b031b004863b7ee5c24f223773dda1fa80afc502))


### Changed

* **engine:** one WAV reader for ox-stt and ox-align, decoded straight into the padded buffer ([#13](https://github.com/anatolykoptev/ox-say/issues/13)) ([#362](https://github.com/anatolykoptev/ox-say/issues/362)) ([b49960e](https://github.com/anatolykoptev/ox-say/commit/b49960e266dadc9ecbbced98bc5103b5ed0092d0))

## [0.1.28](https://github.com/anatolykoptev/ox-say/compare/v0.1.27...v0.1.28) (2026-10-23)


### Fixed

* **dictation:** a dictation survives a daemon restart; [#213](https://github.com/anatolykoptev/ox-say/issues/213) follow-ups ([#217](https://github.com/anatolykoptev/ox-say/issues/217)) ([d4c689b](https://github.com/anatolykoptev/ox-say/commit/d4c689b775bab3b5568dd63f28a7f2579261d0bc))
* **dictation:** duck restores expire and use a relative quiet check; sign-release checks entitlements key by key ([#215](https://github.com/anatolykoptev/ox-say/issues/215)) ([892d968](https://github.com/anatolykoptev/ox-say/commit/892d96808f71b1fb0b08a739ca58f172f4a53796))
* **dictation:** read the selection through Accessibility before ⌘C; the Speaking pill never covers a dictation ([#219](https://github.com/anatolykoptev/ox-say/issues/219)) ([9a75c33](https://github.com/anatolykoptev/ox-say/commit/9a75c33abf29bf0308de09a46942f9fd790a63d7))

## [0.1.27](https://github.com/anatolykoptev/ox-say/compare/v0.1.26...v0.1.27) (2026-10-23)


### Fixed

* **align:** catch every exception in main — exit 1, not 134; metallib review nits ([#208](https://github.com/anatolykoptev/ox-say/issues/208)) ([637c1ed](https://github.com/anatolykoptev/ox-say/commit/637c1ed31cc811a383a7e09ae8e139a857a8caf9))
* **dictation:** an update install waits for the dictation, and the notices that matter are kept ([#209](https://github.com/anatolykoptev/ox-say/issues/209)) ([935935e](https://github.com/anatolykoptev/ox-say/commit/935935e30e32df398f02f471c08f9d5670b8746f))
* **dictation:** type the text when the clipboard holds an iPhone copy — the copy survives ([#212](https://github.com/anatolykoptev/ox-say/issues/212)) ([cec1526](https://github.com/anatolykoptev/ox-say/commit/cec1526e40a98f4bee2fe05eeabdc5cf17fe5383))

## [0.1.26](https://github.com/anatolykoptev/ox-say/compare/v0.1.25...v0.1.26) (2026-10-23)


### Fixed

* **align:** free every ggml resource before exit — no Metal abort after a good run ([#203](https://github.com/anatolykoptev/ox-say/issues/203)) ([155d10c](https://github.com/anatolykoptev/ox-say/commit/155d10c5be86beaebaa102b74b321a37695be39d))


### Performance

* **engine:** ship precompiled Metal libraries — no shader compile at first run ([#206](https://github.com/anatolykoptev/ox-say/issues/206)) ([7fd3240](https://github.com/anatolykoptev/ox-say/commit/7fd3240230d3bb58c1f128dfafbdf69c19eb454f))

## [0.1.25](https://github.com/anatolykoptev/ox-say/compare/v0.1.24...v0.1.25) (2026-10-22)


### Added

* **dictation:** lower all sound while dictating — a choice next to pausing the music ([#199](https://github.com/anatolykoptev/ox-say/issues/199)) ([323726d](https://github.com/anatolykoptev/ox-say/commit/323726d348b375c83598c6ac80b90b44b7090704))

## [0.1.24](https://github.com/anatolykoptev/ox-say/compare/v0.1.23...v0.1.24) (2026-10-21)


### Added

* **dictation:** check for updates automatically and show them in the menu ([#197](https://github.com/anatolykoptev/ox-say/issues/197)) ([3f3162f](https://github.com/anatolykoptev/ox-say/commit/3f3162fcd1a29e7ec73ee5b9f726bf60b18728de))
* **dictation:** main window shell — Open OxSay, menu bar, activation policy ([#186](https://github.com/anatolykoptev/ox-say/issues/186)) ([f061bca](https://github.com/anatolykoptev/ox-say/commit/f061bcaf5f65cf14b63302ef8bb342bd981c1b3a))
* **dictation:** never lose a dictation — recent dictations, paste last, unread-paste notice ([#192](https://github.com/anatolykoptev/ox-say/issues/192)) ([110e281](https://github.com/anatolykoptev/ox-say/commit/110e281714d63a38959b049d8467c2b2033780b1))
* **dictation:** pause Music and Spotify while dictating ([#194](https://github.com/anatolykoptev/ox-say/issues/194)) ([cb1ba56](https://github.com/anatolykoptev/ox-say/commit/cb1ba56685c93366975b66f4c906cc522a60dd02))
* **produce:** per-phrase delivery op (style, pause) and job clone_mode ([#182](https://github.com/anatolykoptev/ox-say/issues/182)) ([ff420d1](https://github.com/anatolykoptev/ox-say/commit/ff420d174761f337d8ad7b76383d0d6140fbac9f))
* **produce:** per-phrase pace op (ffmpeg atempo) ([#184](https://github.com/anatolykoptev/ox-say/issues/184)) ([d913aeb](https://github.com/anatolykoptev/ox-say/commit/d913aeb2384acb605638e91a7b12601cb632984b))
* **say:** expand Russian numbers on the plain-speech routes ([#178](https://github.com/anatolykoptev/ox-say/issues/178)) ([c1c9ebc](https://github.com/anatolykoptev/ox-say/commit/c1c9ebc95fe25806698ad48403aa2fac4fe568e8))


### Fixed

* **dictation:** keep the dictation pill visible — owner-scoped clears, deterministic show, overlay logging ([#190](https://github.com/anatolykoptev/ox-say/issues/190)) ([8e96101](https://github.com/anatolykoptev/ox-say/commit/8e961018a259f6b04f2dcea60a78c344bc062f37))


### Performance

* **engine:** open the first STT session after idle without a fixed 500 ms wait ([#196](https://github.com/anatolykoptev/ox-say/issues/196)) ([f85fc06](https://github.com/anatolykoptev/ox-say/commit/f85fc06177785f2320cf90dca0286d5b1f65288e))

## [0.1.23](https://github.com/anatolykoptev/ox-say/compare/v0.1.22...v0.1.23) (2026-10-16)


### Added

* **config:** default the engine dir to the daemon's bundle Helpers ([#170](https://github.com/anatolykoptev/ox-say/issues/170)) ([7e43706](https://github.com/anatolykoptev/ox-say/commit/7e43706c667bfd7b57606c7ad5ebfa20de539573))
* **dictation:** app and service version handshake that waits for idle, stronger update check ([#176](https://github.com/anatolykoptev/ox-say/issues/176)) ([0b3f6ec](https://github.com/anatolykoptev/ox-say/commit/0b3f6ecd12f61b0d3e35cef918282e6a8ebd1d07))
* **dictation:** voiceover from Word, RTF, ODT and PDF, with a review sheet ([#173](https://github.com/anatolykoptev/ox-say/issues/173)) ([0767a87](https://github.com/anatolykoptev/ox-say/commit/0767a87062e5e9b9541ee318d527e2792e06919b))

## [0.1.22](https://github.com/anatolykoptev/ox-say/compare/v0.1.21...v0.1.22) (2026-10-15)


### Added

* **dictation:** tidy menu, Studio tools, About panel and app icon ([#167](https://github.com/anatolykoptev/ox-say/issues/167)) ([758001b](https://github.com/anatolykoptev/ox-say/commit/758001ba9ccd8f80c5a01541ae4565e9ce044446))

## [0.1.21](https://github.com/anatolykoptev/ox-say/compare/v0.1.20...v0.1.21) (2026-10-15)


### Added

* **daemon:** supervise the VoxCPM2 engine (audio.cpp) on Apple Silicon ([#138](https://github.com/anatolykoptev/ox-say/issues/138)) ([236dc76](https://github.com/anatolykoptev/ox-say/commit/236dc7689d0cfbfdc9d4f473fcd64db0d3566a16))
* **engine:** opt-in VoxCPM2 engine build and model fetch (Apple Silicon) ([#136](https://github.com/anatolykoptev/ox-say/issues/136)) ([5a121ff](https://github.com/anatolykoptev/ox-say/commit/5a121ff87391449679d20847fe2ef26826574d08))
* **mcp,cli:** expose VoxCPM2 knobs, voice design and voice updates to agents; document ([#161](https://github.com/anatolykoptev/ox-say/issues/161)) ([f662ff6](https://github.com/anatolykoptev/ox-say/commit/f662ff6edf427f06859909ac7667ddc3b0b42892))
* **produce:** CLI and MCP surfaces for long-form voiceover; document ([#164](https://github.com/anatolykoptev/ox-say/issues/164)) ([21c5346](https://github.com/anatolykoptev/ox-say/commit/21c53466c03057aeb29bbfc49b7ca025c063b9cc))
* **produce:** long-form voiceover jobs — one at a time, cancel, resume, chunk edits, dictation yield, battery pause ([#155](https://github.com/anatolykoptev/ox-say/issues/155)) ([561a540](https://github.com/anatolykoptev/ox-say/commit/561a540e5c4b7d6b433761ffe23c0dd128bb0611))
* **produce:** project manifest v1 and the streaming assembly of a voiceover ([#152](https://github.com/anatolykoptev/ox-say/issues/152)) ([3893cb5](https://github.com/anatolykoptev/ox-say/commit/3893cb5a9abcf14961204957ca1addac50dd19e6))
* **produce:** strict PCM I/O and the take core — render, cache and gate voiceover chunks ([#148](https://github.com/anatolykoptev/ox-say/issues/148)) ([2c0699d](https://github.com/anatolykoptev/ox-say/commit/2c0699df8210b91d130d9e9e17a141ff3c2f80a3))
* **tts:** loudness_lufs normalisation of a finished take ([#150](https://github.com/anatolykoptev/ox-say/issues/150)) ([08efad1](https://github.com/anatolykoptev/ox-say/commit/08efad1b423e4cc2cf919b5f36b5bc818228b904))
* **tts:** route speech to VoxCPM2 by model or voice (styles, clone modes, runaway guard) ([#142](https://github.com/anatolykoptev/ox-say/issues/142)) ([0ca67ac](https://github.com/anatolykoptev/ox-say/commit/0ca67ac40d617496b039de316e7ebfbadd1401b8))
* **voices:** design a voice from a description, keep the take you like ([#159](https://github.com/anatolykoptev/ox-say/issues/159)) ([caf946f](https://github.com/anatolykoptev/ox-say/commit/caf946fc4cb55033034d020b2b9896bd128dc77f))
* **voices:** per-voice engine, style and design origin; repairs keep them ([#140](https://github.com/anatolykoptev/ox-say/issues/140)) ([6fc6a11](https://github.com/anatolykoptev/ox-say/commit/6fc6a1184184f02691d21bbcacae7c07e811d46c))
* **vscript:** speak Russian numbers as words in long-form voiceover ([#163](https://github.com/anatolykoptev/ox-say/issues/163)) ([8f95f26](https://github.com/anatolykoptev/ox-say/commit/8f95f2604266f431542d9c0fc7043fe6c0c0e750))
* **vscript:** split voiceover scripts into chunks with pause and style markup ([#145](https://github.com/anatolykoptev/ox-say/issues/145)) ([a7cdf21](https://github.com/anatolykoptev/ox-say/commit/a7cdf21c791dc6a1a99646de7452b9b5ade1f688))
* **wordalign:** WER with ASR-slip and number tolerance, word timings and subtitle cues ([#144](https://github.com/anatolykoptev/ox-say/issues/144)) ([0f9cb0a](https://github.com/anatolykoptev/ox-say/commit/0f9cb0a338adc9acb5595c2441a64855ee1f11fd))


### Fixed

* **daemon:** set loudness with a constant gain and a true-peak limiter instead of loudnorm ([#166](https://github.com/anatolykoptev/ox-say/issues/166)) ([50d5b03](https://github.com/anatolykoptev/ox-say/commit/50d5b03f702b3d16cd2474e1a2bacfdc850ebb3e))
* **dictation:** never read or restore a Universal Clipboard copy ([#157](https://github.com/anatolykoptev/ox-say/issues/157)) ([ebb5361](https://github.com/anatolykoptev/ox-say/commit/ebb5361b8bed6dd9450943a9f0ce70bc49eb48b5))
* **dictation:** never report a failed update download as success ([#134](https://github.com/anatolykoptev/ox-say/issues/134)) ([8c544c2](https://github.com/anatolykoptev/ox-say/commit/8c544c24e2bfac6c6f89333ba0f8e5e86886114a)), closes [#132](https://github.com/anatolykoptev/ox-say/issues/132)
* **dictation:** show every update-check result and fix the hidden pill message ([#131](https://github.com/anatolykoptev/ox-say/issues/131)) ([5ff0bca](https://github.com/anatolykoptev/ox-say/commit/5ff0bcad11267ff95a1a20887dd5bed091f7fde7))

## [0.1.20](https://github.com/anatolykoptev/ox-say/compare/v0.1.19...v0.1.20) (2026-10-14)


### Fixed

* **dictation:** repair a stale Accessibility grant and log how text was delivered ([#128](https://github.com/anatolykoptev/ox-say/issues/128)) ([37ae2e2](https://github.com/anatolykoptev/ox-say/commit/37ae2e2512aae7c0132c63a3504e433edcddfc4e))
* **release:** retry stapler validate on transient network errors ([#126](https://github.com/anatolykoptev/ox-say/issues/126)) ([4f58ee0](https://github.com/anatolykoptev/ox-say/commit/4f58ee0be44489df8caa331920f4f1b2db969e96))

## [0.1.19](https://github.com/anatolykoptev/ox-say/compare/v0.1.18...v0.1.19) (2026-10-14)


### Fixed

* **voices:** keep a reference clip and its transcript describing the same audio ([#121](https://github.com/anatolykoptev/ox-say/issues/121)) ([353ad91](https://github.com/anatolykoptev/ox-say/commit/353ad91ceab752696ae8838745b55ef5e662763f))


### Documentation

* **performance:** add the Intel Mac measurements ([#119](https://github.com/anatolykoptev/ox-say/issues/119)) ([a3a2466](https://github.com/anatolykoptev/ox-say/commit/a3a246668b7b3e64083fbce38ef6ae183ad86469))

## [0.1.18](https://github.com/anatolykoptev/ox-say/compare/v0.1.17...v0.1.18) (2026-10-14)


### Added

* **bench:** measure the engines on Apple Silicon ([#114](https://github.com/anatolykoptev/ox-say/issues/114)) ([1d1cdf4](https://github.com/anatolykoptev/ox-say/commit/1d1cdf4da756a381b1c8735c303ef22d25c3fa54))
* **daemon:** share the GPU on unified memory (OX_SAY_GPU_MEMORY) ([#104](https://github.com/anatolykoptev/ox-say/issues/104)) ([aacee20](https://github.com/anatolykoptev/ox-say/commit/aacee20db2a58d678ab2f2818fc1a887841eff53))
* **engine:** build the engines natively for arm64 ([#105](https://github.com/anatolykoptev/ox-say/issues/105)) ([64bf3cf](https://github.com/anatolykoptev/ox-say/commit/64bf3cfd1d199a012ed87a6f871d027f3bdf46cf))
* **release:** package and install per architecture ([#110](https://github.com/anatolykoptev/ox-say/issues/110)) ([6220c64](https://github.com/anatolykoptev/ox-say/commit/6220c64bd3d12197f97324d038f648bf5d02abeb))


### Fixed

* install path — Homebrew PATH, macOS 13.3 floor, get.sh robustness ([#118](https://github.com/anatolykoptev/ox-say/issues/118)) ([9dc70da](https://github.com/anatolykoptev/ox-say/commit/9dc70da768cbd43f172f4a3a99b0054b7bd7aba7))


### Documentation

* describe ox-say on Apple Silicon and Intel ([#117](https://github.com/anatolykoptev/ox-say/issues/117)) ([59ea440](https://github.com/anatolykoptev/ox-say/commit/59ea44027db38e008dccfe429357012b1195d852))

## [0.1.17](https://github.com/anatolykoptev/ox-say/compare/v0.1.16...v0.1.17) (2026-10-10)


### Fixed

* **mcp:** back to stateless + go-mcpserver v0.21.0 (MCP 2026-07-28) ([#102](https://github.com/anatolykoptev/ox-say/issues/102)) ([4be6f08](https://github.com/anatolykoptev/ox-say/commit/4be6f08b0f244acfe59de0a2c94ff601a6886bac))

## [0.1.16](https://github.com/anatolykoptev/ox-say/compare/v0.1.15...v0.1.16) (2026-10-08)


### Fixed

* **mcp:** enable stateful sessions for standalone GET stream ([#100](https://github.com/anatolykoptev/ox-say/issues/100)) ([e2d67a7](https://github.com/anatolykoptev/ox-say/commit/e2d67a71e3934f7aac0be71a943b25eeace5c322))

## [0.1.15](https://github.com/anatolykoptev/ox-say/compare/v0.1.14...v0.1.15) (2026-10-04)


### Added

* per-language voice picks and a voice preview in the menu ([#98](https://github.com/anatolykoptev/ox-say/issues/98)) ([0b843f1](https://github.com/anatolykoptev/ox-say/commit/0b843f173865635fd1632200f028d8fd79f14ab2))

## [0.1.14](https://github.com/anatolykoptev/ox-say/compare/v0.1.13...v0.1.14) (2026-10-04)


### Added

* per-language default voices and an in-app update check ([#96](https://github.com/anatolykoptev/ox-say/issues/96)) ([c0e35d7](https://github.com/anatolykoptev/ox-say/commit/c0e35d7491f7f933d7cb738cbb3d9438d34ea3f4))

## [0.1.13](https://github.com/anatolykoptev/ox-say/compare/v0.1.12...v0.1.13) (2026-10-04)


### Added

* OX_SAY_VOICE pins the default speech voice ([#94](https://github.com/anatolykoptev/ox-say/issues/94)) ([d10f65c](https://github.com/anatolykoptev/ox-say/commit/d10f65c5e7eaf1a3df82f13b3ebe39ec31204783))

## [0.1.12](https://github.com/anatolykoptev/ox-say/compare/v0.1.11...v0.1.12) (2026-10-04)


### Added

* **dictation:** speak the selected text via a macOS service ([#92](https://github.com/anatolykoptev/ox-say/issues/92)) ([9d0e363](https://github.com/anatolykoptev/ox-say/commit/9d0e36386dcbbcbba9cfd98e1029d600932ade88))


### Documentation

* describe dictation streaming, its diagnostics and the STT pre-warm ([#89](https://github.com/anatolykoptev/ox-say/issues/89)) ([71c61fe](https://github.com/anatolykoptev/ox-say/commit/71c61fe873383c1127fb155d1ad6ccfd367ff4ab))

## [0.1.11](https://github.com/anatolykoptev/ox-say/compare/v0.1.10...v0.1.11) (2026-10-02)


### Added

* **stt:** default to the q8_0 Parakeet weights ([#86](https://github.com/anatolykoptev/ox-say/issues/86)) ([d92e5af](https://github.com/anatolykoptev/ox-say/commit/d92e5afb8872243b0a59b2f0a54bffc77e96a942))

## [0.1.10](https://github.com/anatolykoptev/ox-say/compare/v0.1.9...v0.1.10) (2026-10-01)


### Added

* **stt:** pre-warm a paged-out model when a session opens ([#82](https://github.com/anatolykoptev/ox-say/issues/82)) ([a27ca06](https://github.com/anatolykoptev/ox-say/commit/a27ca067ee1431741a22432f5ca7c8bbd003cebe))


### Fixed

* **install:** run the LaunchAgent as an Interactive job ([#84](https://github.com/anatolykoptev/ox-say/issues/84)) ([5a37f0a](https://github.com/anatolykoptev/ox-say/commit/5a37f0a4c5be0fb531965ecde0bb56601364043f))

## [0.1.9](https://github.com/anatolykoptev/ox-say/compare/v0.1.8...v0.1.9) (2026-10-01)


### Added

* **dictation:** log one timing line per dictation, without text ([#80](https://github.com/anatolykoptev/ox-say/issues/80)) ([1163379](https://github.com/anatolykoptev/ox-say/commit/11633790c394a865503deb106b4bbc825f30c576))
* **stt:** report why each session segment was cut ([#79](https://github.com/anatolykoptev/ox-say/issues/79)) ([12ee6b6](https://github.com/anatolykoptev/ox-say/commit/12ee6b6adb89c752c14e2a474babacc84a5ffff0))

## [0.1.8](https://github.com/anatolykoptev/ox-say/compare/v0.1.7...v0.1.8) (2026-10-01)


### Fixed

* **daemon:** arbitrate the GPU both ways with a shared lease ([#76](https://github.com/anatolykoptev/ox-say/issues/76)) ([513a090](https://github.com/anatolykoptev/ox-say/commit/513a0903f0d892348c9e3d2b424149ed5cd28462))

## [0.1.7](https://github.com/anatolykoptev/ox-say/compare/v0.1.6...v0.1.7) (2026-10-01)


### Fixed

* **daemon:** hold the engine guard across AddVoice normalization ([#69](https://github.com/anatolykoptev/ox-say/issues/69)) ([98aa2e9](https://github.com/anatolykoptev/ox-say/commit/98aa2e9c4e66bf9c8c83dbf282f746e0764c57e3))
* **daemon:** keepalive for long tool calls; bound the STT seconds ([#74](https://github.com/anatolykoptev/ox-say/issues/74)) ([53f130c](https://github.com/anatolykoptev/ox-say/commit/53f130c272259131fbfcf188258d78a9a3f930b4))
* **engine:** deliver the start error to callers that overlapped the attempt ([#66](https://github.com/anatolykoptev/ox-say/issues/66)) ([b65488c](https://github.com/anatolykoptev/ox-say/commit/b65488c8381ea3e1fd9e6a974638447e5c22d240))
* **engine:** gate LiveURL on stopping children; validate AddVoice before the guard ([#70](https://github.com/anatolykoptev/ox-say/issues/70), [#67](https://github.com/anatolykoptev/ox-say/issues/67)) ([#75](https://github.com/anatolykoptev/ox-say/issues/75)) ([ebbe828](https://github.com/anatolykoptev/ox-say/commit/ebbe8286200d092398442a4003427686667356b4))
* **engine:** reap an orphan only when its start time matches the pidfile ([#72](https://github.com/anatolykoptev/ox-say/issues/72)) ([f9eecab](https://github.com/anatolykoptev/ox-say/commit/f9eecab3e541226bfb8027f2539e9dacbcff8cf6))

## [0.1.6](https://github.com/anatolykoptev/ox-say/compare/v0.1.5...v0.1.6) (2026-10-01)


### Fixed

* **dictation:** layout-aware ⌘V; clipboard snapshot keeps order, skips promises ([#57](https://github.com/anatolykoptev/ox-say/issues/57)) ([f3d8911](https://github.com/anatolykoptev/ox-say/commit/f3d891163701e08e549c87d06cc9afbe6c1f0df8))
* **dictation:** refresh the shortcut menu on every open, scope the ended reason ([#59](https://github.com/anatolykoptev/ox-say/issues/59)) ([f2e8ba0](https://github.com/anatolykoptev/ox-say/commit/f2e8ba066663a2e9dbf7657b2683340de8012348))
* **engine:** close unframed-body and content-type gaps in local HTTP servers ([#60](https://github.com/anatolykoptev/ox-say/issues/60)) ([562ce19](https://github.com/anatolykoptev/ox-say/commit/562ce19414cc6f07aa70a8ac3d9d1ac277783df8)), closes [#40](https://github.com/anatolykoptev/ox-say/issues/40)
* **engine:** ox-align -ng skips Metal; build fails if the switch disappears ([#54](https://github.com/anatolykoptev/ox-say/issues/54)) ([7e77569](https://github.com/anatolykoptev/ox-say/commit/7e77569d3336f01383087342c05f22b228b973f4)), closes [#50](https://github.com/anatolykoptev/ox-say/issues/50) [#53](https://github.com/anatolykoptev/ox-say/issues/53) [#41](https://github.com/anatolykoptev/ox-say/issues/41)
* **stt:** scale the transcription timeout with audio duration ([#61](https://github.com/anatolykoptev/ox-say/issues/61)) ([072f2c5](https://github.com/anatolykoptev/ox-say/commit/072f2c590be80316af20daffcc097f0deea5be45))

## [0.1.5](https://github.com/anatolykoptev/ox-say/compare/v0.1.4...v0.1.5) (2026-10-01)


### Fixed

* **daemon:** cap the daemon log and drop per-chunk access lines ([#48](https://github.com/anatolykoptev/ox-say/issues/48)) ([7ba4455](https://github.com/anatolykoptev/ox-say/commit/7ba44559f3facf3901206b8127e9c4895ee42cfd)), closes [#9](https://github.com/anatolykoptev/ox-say/issues/9)
* **dictation:** tag feed chunks with the dictation generation ([#51](https://github.com/anatolykoptev/ox-say/issues/51)) ([ee89b91](https://github.com/anatolykoptev/ox-say/commit/ee89b917b155cb9718f76b7041580d8c0aaea45c))
* **stt:** -ng skips Metal entirely, ~50 s off a fresh binary's start ([#49](https://github.com/anatolykoptev/ox-say/issues/49)) ([2bc396f](https://github.com/anatolykoptev/ox-say/commit/2bc396f7a08a589d1ff23e1438d37efa44997ea3))

## [0.1.4](https://github.com/anatolykoptev/ox-say/compare/v0.1.3...v0.1.4) (2026-09-30)


### Added

* **dictation:** stream the recording into a transcription session ([#45](https://github.com/anatolykoptev/ox-say/issues/45)) ([898a09c](https://github.com/anatolykoptev/ox-say/commit/898a09c31e4dd2d728d5b83a2574005f9970da4a))

## [0.1.3](https://github.com/anatolykoptev/ox-say/compare/v0.1.2...v0.1.3) (2026-09-30)


### Added

* **stt:** proxy streaming transcription sessions on the resident server ([#43](https://github.com/anatolykoptev/ox-say/issues/43)) ([21d4c12](https://github.com/anatolykoptev/ox-say/commit/21d4c1292db1f569efddccbf043183d6e1f4d600))
* **stt:** VAD-segmented streaming transcription sessions in ox-stt --serve ([#42](https://github.com/anatolykoptev/ox-say/issues/42)) ([52b4ebf](https://github.com/anatolykoptev/ox-say/commit/52b4ebf95bb02596e1abb6d91ac2dfecedd827db))

## [0.1.2](https://github.com/anatolykoptev/ox-say/compare/v0.1.1...v0.1.2) (2026-09-30)


### Added

* **stt:** ox-stt --serve keeps the Parakeet model resident ([#34](https://github.com/anatolykoptev/ox-say/issues/34)) ([43f4971](https://github.com/anatolykoptev/ox-say/commit/43f49718997cc231e7bfda8e0d7f1ca7e25f841e))
* **stt:** resident CPU speech-to-text server with CLI fallback ([#36](https://github.com/anatolykoptev/ox-say/issues/36)) ([148f1ae](https://github.com/anatolykoptev/ox-say/commit/148f1aebae0c5132bfceb5f63e5e1eca7c96e698))

## [0.1.1](https://github.com/anatolykoptev/ox-say/compare/v0.1.0...v0.1.1) (2026-09-30)


### Added

* ship the dictation app in releases ([#26](https://github.com/anatolykoptev/ox-say/issues/26)) ([bf22aae](https://github.com/anatolykoptev/ox-say/commit/bf22aae1cb293afff4caf4c6214491d081fbe61f))
* sign and notarize the dictation app in releases ([#31](https://github.com/anatolykoptev/ox-say/issues/31)) ([b5bb0e6](https://github.com/anatolykoptev/ox-say/commit/b5bb0e6da7961e7f4aacd5fa4bdc51ea96d9880e))


### Fixed

* **dictation:** a slow first transcription no longer looks like a hang ([#33](https://github.com/anatolykoptev/ox-say/issues/33)) ([58068e9](https://github.com/anatolykoptev/ox-say/commit/58068e9642741627aed97bbfc000bdf3389b41b5))

## 0.1.0 (2026-09-30)


### Added

* **align:** ox-align wav2vec2 CTC emissions on ggml ([#12](https://github.com/anatolykoptev/ox-say/issues/12)) ([94e33a1](https://github.com/anatolykoptev/ox-say/commit/94e33a16dcd44d35be6c0eb3e117c864cc1b3bd0))
* **dictation:** menu-bar app that types what you say ([#19](https://github.com/anatolykoptev/ox-say/issues/19)) ([efb3275](https://github.com/anatolykoptev/ox-say/commit/efb3275f65e5e12d4c1fec12e1b5178684da1994))
* **engine:** MPS matrix multiply on discrete AMD GPUs ([#3](https://github.com/anatolykoptev/ox-say/issues/3)) ([f06c0b1](https://github.com/anatolykoptev/ox-say/commit/f06c0b18968639f3f23ef1b77f25315a9fe8a874))
* **engine:** pinned qwentts.cpp build for Intel Macs with AMD GPUs ([55ab979](https://github.com/anatolykoptev/ox-say/commit/55ab97965b2b8ec10f97eb733a133adfcc2cc601))
* **install:** LaunchAgent and install/uninstall scripts ([#8](https://github.com/anatolykoptev/ox-say/issues/8)) ([3cbe998](https://github.com/anatolykoptev/ox-say/commit/3cbe9985255f8528c541c53159f73b941d3e2a11))
* one-command install from prebuilt releases ([#18](https://github.com/anatolykoptev/ox-say/issues/18)) ([500e83b](https://github.com/anatolykoptev/ox-say/commit/500e83bc6e1210f910932e42e3fbfef9f54b725f))
* ox-say daemon, CLI and MCP server ([#2](https://github.com/anatolykoptev/ox-say/issues/2)) ([d07b0e0](https://github.com/anatolykoptev/ox-say/commit/d07b0e071986f47110457ca06b9e401c0e09a3c7))
* speech-to-text in the daemon (HTTP, MCP, CLI) ([#10](https://github.com/anatolykoptev/ox-say/issues/10)) ([7e19697](https://github.com/anatolykoptev/ox-say/commit/7e196976ea27de044d5f86d377c2c2d110bc250b))
* **stt:** ox-stt speech-to-text engine (Parakeet TDT, Whisper) ([#4](https://github.com/anatolykoptev/ox-say/issues/4)) ([96de1bb](https://github.com/anatolykoptev/ox-say/commit/96de1bbe8c315a7c30b1e87916ec4d760c85a6c6))


### Fixed

* **engine:** make the MPS mul_mat path opt-in ([#15](https://github.com/anatolykoptev/ox-say/issues/15)) ([43f2767](https://github.com/anatolykoptev/ox-say/commit/43f27676233ea08533d6aeb101fe55d4861edad8))
* **engine:** make tts-server local-only ([#5](https://github.com/anatolykoptev/ox-say/issues/5)) ([7f823a1](https://github.com/anatolykoptev/ox-say/commit/7f823a1a88cdf361d6ed52f95756377337bf7f0f))
