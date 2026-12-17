import XCTest
@testable import DictationCore

/// Command mode's observation: a compact text view of the frontmost window and the
/// id/label -> element map behind it. Everything runs on synthetic trees through a
/// fake `AXNodeSource`; no real Accessibility call and no app is touched.
final class CommandObservationTests: XCTestCase {
    /// A tree of fake nodes keyed by Int; counts reads and can advance a fake clock per read.
    private final class FakeTree: AXNodeSource {
        var nodes: [Int: AXNodeRead<Int>] = [:]
        var reads = 0
        var onRead: () -> Void = {}
        private var next = 1

        func read(_ element: Int) -> AXNodeRead<Int>? {
            reads += 1
            onRead()
            return nodes[element]
        }

        /// Adds a node and returns its handle.
        @discardableResult
        func add(_ role: String, _ title: String? = nil, description: String? = nil, value: String? = nil,
                 frame: CGRect? = CGRect(x: 10, y: 10, width: 50, height: 20),
                 children: [Int] = [], placeholder: String? = nil, enabled: Bool? = nil,
                 selected: Bool? = nil, number: Double? = nil, subrole: String? = nil) -> Int {
            let id = next
            next += 1
            nodes[id] = AXNodeRead(role: role, title: title, description: description, value: value,
                                   frame: frame, children: children, placeholder: placeholder,
                                   enabled: enabled, selected: selected, number: number, subrole: subrole)
            return id
        }

        func window(_ title: String?, children: [Int]) -> Int {
            add("AXWindow", title, frame: CGRect(x: 0, y: 0, width: 300, height: 400), children: children)
        }
    }

    private func build(_ tree: FakeTree, windows: [Int], focusedWindow: Int? = nil, focused: Int? = nil,
                       selected: String? = nil, menuBar: Int? = nil, mainWindow: Int? = nil, limits: CommandObservationLimits = .standard,
                       now: @escaping () -> TimeInterval = { 0 }) -> CommandObservation<Int> {
        CommandObservation.build(source: tree, appName: "Calculator", windows: windows,
                                 focusedWindow: focusedWindow, focusedElement: focused,
                                 selectedText: selected, menuBar: menuBar, mainWindow: mainWindow, limits: limits, now: now)
    }

    private func treeLines(_ o: CommandObservation<Int>) -> [String] {
        let lines = o.text.components(separatedBy: "\n")
        return Array(lines.drop(while: { $0 != "tree:" }).dropFirst())
    }

    // MARK: element state and values

    /// The one window with the given children, built and printed as tree lines.
    private func lines(_ t: FakeTree, _ children: [Int]) -> [String] {
        let w = t.window("W", children: children)
        return treeLines(build(t, windows: [w], focusedWindow: w))
    }

    func testTextFieldShowsLabelAndValueNeverValueAsLabel() {
        let t = FakeTree()
        let f = t.add("AXTextField", description: "Subject", value: "Hello")
        XCTAssertEqual(lines(t, [f]), [#"e1 AXTextField "Subject" = "Hello""#])
    }

    func testTextFieldPlaceholderIsTheLabelWhenNothingElseNamesIt() {
        let t = FakeTree()
        let f = t.add("AXSearchField", value: "cats", placeholder: "Search")
        XCTAssertEqual(lines(t, [f]), [#"e1 AXSearchField "Search" = "cats""#])
    }

    /// Mutation: dropping the `collapse(value) == hint` comparison -> the placeholder prints as typed text -> RED.
    func testAValueEqualToThePlaceholderPrintsAsEmptyWithTheHint() {
        let t = FakeTree()
        let f = t.add("AXTextArea", description: "Message input",
                      value: "Ask Claude. ⌘ Esc to focus or unfocus Claude",
                      placeholder: "Ask Claude. ⌘ Esc to focus or unfocus Claude")
        XCTAssertEqual(lines(t, [f]), [#"e1 AXTextArea "Message input" (empty; placeholder "Ask Claude. ⌘ Esc to focus or…")"#])
    }

    func testAnEmptyValueWithAPlaceholderPrintsTheHintAndWithoutOneNothing() {
        let t = FakeTree()
        let a = t.add("AXTextField", description: "Subject", value: "", placeholder: "Add a subject")
        let b = t.add("AXTextField", description: "Cc", value: "")
        XCTAssertEqual(lines(t, [a, b]), [#"e1 AXTextField "Subject" (empty; placeholder "Add a subject")"#,
                                         #"e2 AXTextField "Cc""#])
    }

    /// Mutation: always printing the placeholder hint -> a real value gains the hint -> RED.
    func testARealValueNextToAPlaceholderPrintsAsBefore() {
        let t = FakeTree()
        let f = t.add("AXTextArea", description: "Message input", value: "hello", placeholder: "Ask Claude")
        XCTAssertEqual(lines(t, [f]), [#"e1 AXTextArea "Message input" = "hello""#])
    }

    func testAFieldLabelledByItsPlaceholderIsNotRepeatedAndEmptyWhenItShowsIt() {
        let t = FakeTree()
        let a = t.add("AXSearchField", value: "Search", placeholder: "Search")
        let b = t.add("AXSearchField", value: "", placeholder: "Find")
        XCTAssertEqual(lines(t, [a, b]), [#"e1 AXSearchField "Search" (empty)"#, #"e2 AXSearchField "Find""#])
    }

    func testUnlabelledTextFieldKeepsValueOnlyAsValue() {
        let t = FakeTree()
        let f = t.add("AXTextField", value: "abc")
        let o = build(t, windows: [t.window("W", children: [f])])
        XCTAssertEqual(treeLines(o), [#"e1 AXTextField "" = "abc""#])
        XCTAssertEqual(o.id(forLabel: "abc"), .missing)
    }

    func testEmptyTextFieldValuePrintsNoEquals() {
        let t = FakeTree()
        let f = t.add("AXTextField", description: "Name", value: "")
        XCTAssertEqual(lines(t, [f]), [#"e1 AXTextField "Name""#])
    }

    func testSecureFieldNeverLeaksItsValue() {
        let t = FakeTree()
        let f = t.add("AXTextField", description: "Password", value: "hunter2", subrole: "AXSecureTextField")
        let g = t.add("AXSecureTextField", description: "PIN", value: "9999")
        let h = t.add("AXTextField", description: "Empty", value: "", subrole: "AXSecureTextField")
        let o = build(t, windows: [t.window("W", children: [f, g, h])])
        XCTAssertEqual(treeLines(o), [#"e1 AXTextField "Password" = ***"#, #"e2 AXSecureTextField "PIN" = ***"#,
                                      #"e3 AXTextField "Empty""#])
        XCTAssertFalse(o.text.contains("hunter2") || o.text.contains("9999"))
    }

    func testSecureFieldWithoutLabelDoesNotUseValueAsLabel() {
        let t = FakeTree()
        let f = t.add("AXTextField", value: "hunter2", subrole: "AXSecureTextField")
        let o = build(t, windows: [t.window("W", children: [f])])
        XCTAssertFalse(o.text.contains("hunter2"))
        XCTAssertEqual(o.label(forID: "e1"), "")
    }

    func testSecureSubroleOutsideTextRolesNeverLabelsByValue() {
        let t = FakeTree()
        let f = t.add("AXGroup", value: "hunter2", subrole: "AXSecureTextField")
        let o = build(t, windows: [t.window("W", children: [f])])
        XCTAssertFalse(o.text.contains("hunter2"))
        XCTAssertEqual(o.label(forID: "e1") ?? "", "")
    }

    func testCheckboxOnOffMixedFromNumericValue() {
        let t = FakeTree()
        let on = t.add("AXCheckBox", "Wi-Fi", number: 1)
        let off = t.add("AXCheckBox", "Bluetooth", number: 0)
        let mixed = t.add("AXCheckBox", "All", number: 2)
        let sw = t.add("AXCheckBox", "Dark", number: 1, subrole: "AXSwitch")
        let radio = t.add("AXRadioButton", "Small", number: 0)
        XCTAssertEqual(lines(t, [on, off, mixed, sw, radio]), [
            #"e1 AXCheckBox "Wi-Fi" [on]"#, #"e2 AXCheckBox "Bluetooth" [off]"#, #"e3 AXCheckBox "All" [mixed]"#,
            #"e4 AXCheckBox "Dark" [on]"#, #"e5 AXRadioButton "Small" [off]"#,
        ])
    }

    func testNumericValueOnOtherRolesPrintsNoState() {
        let t = FakeTree()
        let slider = t.add("AXSlider", "Volume", number: 0.5)
        XCTAssertEqual(lines(t, [slider]), [#"e1 AXSlider "Volume""#])
    }

    func testDisabledAndSelectedMarkers() {
        let t = FakeTree()
        let send = t.add("AXButton", "Send", enabled: false)
        let tab = t.add("AXTab", "Inbox", selected: true)
        let other = t.add("AXTab", "Sent", enabled: true, selected: false)
        let both = t.add("AXRow", "Draft", enabled: false, selected: true)
        XCTAssertEqual(lines(t, [send, tab, other, both]), [
            #"e1 AXButton "Send" [disabled]"#, #"e2 AXTab "Inbox" [selected]"#, #"e3 AXTab "Sent""#,
            #"e4 AXRow "Draft" [disabled] [selected]"#,
        ])
    }

    func testStateMarkersDoNotChangeTheLabelUsedByPress() {
        let t = FakeTree()
        let box = t.add("AXCheckBox", "Wi-Fi", number: 1)
        let o = build(t, windows: [t.window("W", children: [box])])
        XCTAssertEqual(o.id(forLabel: "Wi-Fi"), .found("e1"))
    }

    func testValueIsCappedAtSixtyCharactersWithEllipsis() {
        let t = FakeTree()
        let f = t.add("AXTextField", description: "Body", value: String(repeating: "a", count: 61))
        let exact = t.add("AXTextField", description: "Exact", value: String(repeating: "b", count: 60))
        XCTAssertEqual(lines(t, [f, exact]), [
            #"e1 AXTextField "Body" = "\#(String(repeating: "a", count: 60))…""#,
            #"e2 AXTextField "Exact" = "\#(String(repeating: "b", count: 60))""#,
        ])
    }

    func testCyrillicValueIsCutOnCharactersNotBytes() {
        let t = FakeTree()
        let f = t.add("AXTextField", description: "Текст", value: String(repeating: "я", count: 70))
        XCTAssertEqual(lines(t, [f]), [#"e1 AXTextField "Текст" = "\#(String(repeating: "я", count: 60))…""#])
    }

    func testValueQuotesAndNewlinesAreEscapedAndCollapsed() {
        let t = FakeTree()
        let f = t.add("AXTextArea", description: "Note", value: "say \"hi\"\n\nbye")
        XCTAssertEqual(lines(t, [f]), [#"e1 AXTextArea "Note" = "say \"hi\" bye""#])
    }

    func testStaticTextStillShowsItsValueAsLabel() {
        let t = FakeTree()
        let s = t.add("AXStaticText", value: "42")
        XCTAssertEqual(lines(t, [s]), [#"e1 AXStaticText "42""#])
    }

    func testMenuBarLineListsTopLevelTitlesOnly() {
        let t = FakeTree()
        let sub = t.add("AXMenuItem", "Hidden item")
        let file = t.add("AXMenuBarItem", "File", children: [sub])
        let edit = t.add("AXMenuBarItem", "Edit")
        let untitled = t.add("AXMenuBarItem")
        let bar = t.add("AXMenuBar", children: [file, edit, untitled])
        let w = t.window("W", children: [])
        let o = build(t, windows: [w], focusedWindow: w, menuBar: bar)
        XCTAssertTrue(o.text.contains("menus: File, Edit\ntree:"), o.text)
        XCTAssertFalse(o.text.contains("Hidden item"))
    }

    func testMenuReadsStopAtTheFirstFailedRead() {
        let t = FakeTree()
        let a = t.add("AXMenuBarItem", "File"), b = t.add("AXMenuBarItem", "Edit")
        let bar = t.add("AXMenuBar", children: [a, b])
        t.nodes[a] = nil // a hung app: the read fails
        let w = t.window("W", children: [])
        let before = t.reads
        let o = build(t, windows: [w], focusedWindow: w, menuBar: bar)
        XCTAssertFalse(o.text.contains("menus:"))
        // window (header+walk share one read) + bar + the failed first title; the second title is never read
        XCTAssertEqual(t.reads - before, 3)
    }

    func testNoMenuBarLineWhenAbsentOrEmpty() {
        let t = FakeTree()
        let bar = t.add("AXMenuBar")
        let w = t.window("W", children: [])
        XCTAssertFalse(build(t, windows: [w], menuBar: bar).text.contains("menus:"))
        XCTAssertFalse(build(t, windows: [w]).text.contains("menus:"))
    }

    func testMenuBarIsCappedAndNotCountedInSeen() {
        let t = FakeTree()
        let items = (0..<20).map { t.add("AXMenuBarItem", "M\($0)") }
        let bar = t.add("AXMenuBar", children: items)
        let w = t.window("W", children: [])
        let o = build(t, windows: [w], focusedWindow: w, menuBar: bar)
        XCTAssertTrue(o.text.contains("M11\ntree:"))
        XCTAssertFalse(o.text.contains("M12"))
        XCTAssertEqual(o.seenCount, 1)
    }

    // MARK: format

    func testCalculatorGolden() {
        let t = FakeTree()
        let seven = t.add("AXButton", "7")
        let eight = t.add("AXButton", description: "8")
        let clear = t.add("AXButton", "AC")
        let keypad = t.add("AXGroup", frame: CGRect(x: 0, y: 100, width: 300, height: 300), children: [seven, eight, clear])
        let display = t.add("AXStaticText", value: "42")
        let w = t.window("Calculator", children: [display, keypad])
        let o = build(t, windows: [w], focusedWindow: w, focused: seven)
        let golden = """
        frontmost: Calculator
        windows: "Calculator"
        focused: e2
        selected text: none
        tree:
        e1 AXStaticText "42"
        e2 AXButton "7"
        e3 AXButton "8"
        e4 AXButton "AC"
        """
        XCTAssertEqual(o.text, golden)
        XCTAssertEqual(o.keptCount, 4)
        XCTAssertEqual(o.seenCount, 6) // window, display, keypad and three buttons
        XCTAssertNil(o.cut)
    }

    func testIndentationFollowsKeptAncestorsAndCapsAtTwelve() {
        let t = FakeTree()
        var inner = t.add("AXButton", "leaf")
        for i in (0..<14).reversed() { inner = t.add("AXGroup", "g\(i)", children: [inner]) }
        let o = build(t, windows: [t.window("W", children: [inner])])
        let lines = treeLines(o)
        XCTAssertEqual(lines.count, 15)
        XCTAssertTrue(lines[0].hasPrefix("e1 AXGroup \"g0\""))
        XCTAssertTrue(lines[1].hasPrefix("  e2 "))
        XCTAssertTrue(lines[12].hasPrefix(String(repeating: " ", count: 24) + "e13 "))
        XCTAssertTrue(lines[14].hasPrefix(String(repeating: " ", count: 24) + "e15 AXButton"), "depth 14 indents like depth 12")
    }

    // MARK: pruning

    func testInvisibleNodesAreDropped() {
        let t = FakeTree()
        let shown = t.add("AXButton", "shown")
        let offscreen = t.add("AXButton", "offscreen", frame: CGRect(x: 900, y: 900, width: 50, height: 20))
        let flat = t.add("AXButton", "flat", frame: CGRect(x: 10, y: 10, width: 0, height: 20))
        let nowhere = t.add("AXButton", "nowhere", frame: nil)
        let touching = t.add("AXButton", "touching", frame: CGRect(x: 300, y: 0, width: 50, height: 20))
        let o = build(t, windows: [t.window("W", children: [shown, offscreen, flat, nowhere, touching])])
        XCTAssertEqual(treeLines(o), ["e1 AXButton \"shown\""])
        XCTAssertEqual(o.seenCount, 6)
    }

    func testUnlabelledNonActionableIsDroppedAndKeptChildrenMoveUp() {
        let t = FakeTree()
        let ok = t.add("AXButton", "OK")
        let bare = t.add("AXButton") // actionable without a label stays
        let label = t.add("AXStaticText", "Name", children: [])
        let inner = t.add("AXGroup", children: [ok, label])
        let outer = t.add("AXGroup", children: [inner, bare])
        let o = build(t, windows: [t.window("W", children: [outer])])
        XCTAssertEqual(treeLines(o), [
            "e1 AXButton \"OK\"",
            "e2 AXStaticText \"Name\"",
            "e3 AXButton \"\"",
        ])
    }

    func testLabelPicksTitleThenDescriptionThenValue() {
        let t = FakeTree()
        let a = t.add("AXButton", "", description: "  ", value: "val")
        let b = t.add("AXButton", "title", description: "desc", value: "val")
        let c = t.add("AXButton", nil, description: "desc", value: "val")
        let o = build(t, windows: [t.window("W", children: [a, b, c])])
        XCTAssertEqual(treeLines(o), ["e1 AXButton \"val\"", "e2 AXButton \"title\"", "e3 AXButton \"desc\""])
    }

    func testLabelIsCollapsedEscapedAndCapped() {
        let t = FakeTree()
        let messy = t.add("AXButton", "  Save \n\t as\u{00A0}  copy ")
        let quoted = t.add("AXButton", "say \"hi\" \\ now")
        let long = t.add("AXButton", String(repeating: "x", count: 100))
        let o = build(t, windows: [t.window("W", children: [messy, quoted, long])])
        XCTAssertEqual(treeLines(o), [
            "e1 AXButton \"Save as copy\"",
            "e2 AXButton \"say \\\"hi\\\" \\\\ now\"",
            "e3 AXButton \"\(String(repeating: "x", count: 80))\"",
        ])
    }

    /// A text area's value is shown, not used as its label. The pre-cut comes before the whitespace collapse, so a
    /// value that is a whole document is never collapsed in full: 240 raw characters of "ab  " become 60 pairs,
    /// shown cut to 60 characters with the trailing space trimmed.
    func testTextAreaValueIsPreCutThenCollapsedThenCapped() {
        let t = FakeTree()
        let doc = t.add("AXTextArea", value: String(repeating: "ab  ", count: 1000))
        let o = build(t, windows: [t.window("W", children: [doc])])
        let expected = Array(repeating: "ab", count: 20).joined(separator: " ")
        XCTAssertEqual(treeLines(o), ["e1 AXTextArea \"\" = \"\(expected)…\""])
        XCTAssertEqual(o.id(forLabel: "ab"), .missing)
    }

    func testAKeptNodeUnderADroppedGroupIsIndentedUnderTheKeptAncestor() {
        let t = FakeTree()
        let b = t.add("AXButton", "B")
        let dropped = t.add("AXGroup", children: [b]) // no label, not actionable: not in the text
        let a = t.add("AXGroup", "A", children: [dropped])
        let o = build(t, windows: [t.window("W", children: [a])])
        XCTAssertEqual(treeLines(o), ["e1 AXGroup \"A\"", "  e2 AXButton \"B\""])
    }

    /// A scrolled-away container (wholly outside the window) is not entered; one that intersects, or holds the focus, is.
    /// Mutation: removing the intersection skip -> the hidden container's children are read -> RED.
    func testAContainerWhollyOutsideTheWindowIsNotWalked() {
        let t = FakeTree()
        let hiddenChild = t.add("AXButton", "hidden")
        let away = t.add("AXGroup", frame: CGRect(x: 0, y: 5000, width: 100, height: 100), children: [hiddenChild])
        let shownChild = t.add("AXButton", "shown")
        let partly = t.add("AXGroup", frame: CGRect(x: 250, y: 350, width: 400, height: 400), children: [shownChild])
        let o = build(t, windows: [t.window("W", children: [away, partly])])
        XCTAssertEqual(treeLines(o), ["e1 AXButton \"shown\""])
        XCTAssertEqual(o.seenCount, 4, "window, both groups and the shown button; not the hidden one")
    }

    func testALabelResolvesToItsIDAndAClashIsAmbiguous() {
        let t = FakeTree()
        let a = t.add("AXButton", "Save"), b = t.add("AXButton", "Open"), c = t.add("AXButton", "Open")
        let o = build(t, windows: [t.window("W", children: [a, b, c])])
        XCTAssertEqual(o.id(forLabel: "Save"), .found("e1"))
        XCTAssertEqual(o.id(forLabel: "Open"), .ambiguous(2))
        XCTAssertEqual(o.id(forLabel: "Nope"), .missing)
    }

    func testSelectedTextIsCappedAtTwoHundredCharacters() {
        let t = FakeTree()
        let o = build(t, windows: [t.window("W", children: [])], selected: String(repeating: "s", count: 500))
        XCTAssertEqual(o.text.components(separatedBy: "\n")[3], "selected text: " + String(repeating: "s", count: 200))
    }

    // MARK: budget

    func testBudgetKeepsFocusedSubtreeFirstThenActionableThenLabelledInDocumentOrder() {
        let t = FakeTree()
        let texts = (0..<200).map { t.add("AXStaticText", "t\($0)") }
        let buttons = (0..<150).map { t.add("AXButton", "b\($0)") }
        let inFocus = (0..<100).map { t.add("AXStaticText", "f\($0)") }
        let focusedGroup = t.add("AXGroup", children: inFocus)
        let w = t.window("W", children: texts + buttons + [focusedGroup])
        let o = build(t, windows: [w], focused: focusedGroup)
        let labels = treeLines(o).map { $0.components(separatedBy: "\"")[1] }
        let expected = (0..<50).map { "t\($0)" } + (0..<150).map { "b\($0)" } + (0..<100).map { "f\($0)" }
        XCTAssertEqual(o.keptCount, 300)
        XCTAssertEqual(labels, expected)
        XCTAssertEqual(o.seenCount, 452)
    }

    func testFocusedElementItselfCountsAsItsSubtree() {
        let t = FakeTree()
        let filler = (0..<300).map { t.add("AXButton", "b\($0)") }
        let field = t.add("AXTextField", "Search")
        let o = build(t, windows: [t.window("W", children: filler + [field])], focused: field)
        XCTAssertEqual(o.keptCount, 300)
        XCTAssertTrue(o.text.contains("focused: e300\n"))
        XCTAssertEqual(treeLines(o).last, "e300 AXTextField \"Search\"")
    }

    func testDepthIsRecountedWhenABudgetCutDropsAnAncestor() {
        let t = FakeTree()
        let focusedLeaf = t.add("AXStaticText", "leaf")
        let parent = t.add("AXGroup", "dropped parent", children: [focusedLeaf])
        let filler = (0..<300).map { t.add("AXButton", "b\($0)") }
        let o = build(t, windows: [t.window("W", children: [parent] + filler)], focused: focusedLeaf)
        XCTAssertEqual(treeLines(o).first, "e1 AXStaticText \"leaf\"", "no indent: its parent was cut")
        XCTAssertFalse(o.text.contains("dropped parent"))
        XCTAssertEqual(o.keptCount, 300)
    }

    // MARK: limits

    func testWalkIsCutByTheNodeLimit() {
        let t = FakeTree()
        let kids = (0..<10).map { t.add("AXButton", "b\($0)") }
        let w = t.window("W", children: kids)
        let o = build(t, windows: [w], limits: CommandObservationLimits(seconds: 1, nodes: 4))
        XCTAssertEqual(o.cut, .nodeLimit)
        XCTAssertEqual(o.seenCount, 4)
        XCTAssertEqual(o.keptCount, 3)
        XCTAssertEqual(t.reads, 4, "the walked window is read once: the header title and the walk share the read")
    }

    func testNodeLimitEqualToTreeSizeIsNotACut() {
        let t = FakeTree()
        let kids = (0..<3).map { t.add("AXButton", "b\($0)") }
        let o = build(t, windows: [t.window("W", children: kids)], limits: CommandObservationLimits(seconds: 1, nodes: 4))
        XCTAssertNil(o.cut)
        XCTAssertEqual(o.keptCount, 3)
    }

    func testWalkIsCutByTime() {
        let t = FakeTree()
        var clock: TimeInterval = 100
        t.onRead = { clock += 0.3 }
        let kids = (0..<20).map { t.add("AXButton", "b\($0)") }
        let w = t.window("W", children: kids)
        let o = build(t, windows: [w], limits: CommandObservationLimits(seconds: 1, nodes: 20_000), now: { clock })
        XCTAssertEqual(o.cut, .time)
        XCTAssertLessThan(o.seenCount, 21)
        XCTAssertGreaterThan(o.keptCount, 0)
    }

    // MARK: header

    func testHeaderListsAtMostFiveWindowsSelectedTextAndFocusedNone() {
        let t = FakeTree()
        let ws = (0..<7).map { t.window($0 == 1 ? "Doc \"1\"" : "Doc \($0)", children: []) }
        let o = build(t, windows: ws, selected: " line one\nline  two ")
        let lines = o.text.components(separatedBy: "\n")
        XCTAssertEqual(lines[1], "windows: \"Doc 0\"; \"Doc \\\"1\\\"\"; \"Doc 2\"; \"Doc 3\"; \"Doc 4\"")
        XCTAssertEqual(lines[2], "focused: none")
        XCTAssertEqual(lines[3], "selected text: line one line two")
        XCTAssertEqual(lines[4], "tree:")
    }

    func testWalksTheFocusedWindowAndFallsBackToTheFirst() {
        let t = FakeTree()
        let a = t.window("A", children: [t.add("AXButton", "inA")])
        let b = t.window("B", children: [t.add("AXButton", "inB")])
        XCTAssertEqual(treeLines(build(t, windows: [a, b], focusedWindow: b)), ["e1 AXButton \"inB\""])
        XCTAssertEqual(treeLines(build(t, windows: [a, b])), ["e1 AXButton \"inA\""])
    }

    // MARK: pseudo-windows and the field editor (Finder inline rename)

    /// The untitled AXScrollArea Finder lists next to its real window.
    private func pseudoWindow(_ t: FakeTree) -> Int {
        t.add("AXScrollArea", frame: CGRect(x: 0, y: 0, width: 300, height: 400))
    }

    func testFocusedPseudoWindowFallsBackToTheMainWindowTree() {
        let t = FakeTree()
        let pseudo = pseudoWindow(t)
        let real = t.window("Downloads", children: [t.add("AXButton", "Back")])
        let o = build(t, windows: [pseudo, real], focusedWindow: pseudo, mainWindow: real)
        XCTAssertEqual(treeLines(o), [#"e1 AXButton "Back""#])
        XCTAssertTrue(o.text.contains("windows: \"Downloads\"\n"))
    }

    func testFocusedPseudoWindowFallsBackToTheFirstRealWindowWithoutAMainWindow() {
        let t = FakeTree()
        let pseudo = pseudoWindow(t)
        let real = t.window("Downloads", children: [t.add("AXButton", "Back")])
        XCTAssertEqual(treeLines(build(t, windows: [pseudo, real], focusedWindow: pseudo)), [#"e1 AXButton "Back""#])
    }

    func testUntitledEmptyWindowFallsBackButAnEmptyOnlyWindowStays() {
        let t = FakeTree()
        let blank = t.window(nil, children: [])
        let real = t.window("Downloads", children: [t.add("AXButton", "Back")])
        XCTAssertEqual(treeLines(build(t, windows: [blank, real], focusedWindow: blank)), [#"e1 AXButton "Back""#])
        XCTAssertEqual(treeLines(build(t, windows: [blank], focusedWindow: blank)), [])
    }

    func testNonWindowEntriesAreNotListed() {
        let t = FakeTree()
        let pseudo = pseudoWindow(t)
        let real = t.window("Downloads", children: [])
        let o = build(t, windows: [pseudo, real], focusedWindow: real)
        XCTAssertTrue(o.text.contains("windows: \"Downloads\"\n"))
    }

    func testFocusedTextFieldOutsideTheWalkedWindowIsPrintedAndResolvable() {
        let t = FakeTree()
        let real = t.window("Downloads", children: [t.add("AXButton", "Back")])
        let editor = t.add("AXTextField", value: "untitled folder", frame: CGRect(x: 900, y: 900, width: 50, height: 20))
        let o = build(t, windows: [real], focusedWindow: real, focused: editor)
        XCTAssertTrue(o.text.contains("focused: e2\n"))
        XCTAssertEqual(treeLines(o), [#"e1 AXButton "Back""#, #"e2 AXTextField "" = "untitled folder" [editing]"#])
        XCTAssertEqual(o.element(forID: "e2"), editor)
        XCTAssertEqual(o.role(forID: "e2"), "AXTextField")
    }

    func testFocusedNonTextElementOutsideTheWindowIsNotAdded() {
        let t = FakeTree()
        let real = t.window("Downloads", children: [t.add("AXButton", "Back")])
        let other = t.add("AXButton", "Elsewhere")
        let o = build(t, windows: [real], focusedWindow: real, focused: other)
        XCTAssertTrue(o.text.contains("focused: none\n"))
        XCTAssertEqual(treeLines(o), [#"e1 AXButton "Back""#])
    }

    func testNoWindowsStillAnswers() {
        let o = build(FakeTree(), windows: [])
        XCTAssertEqual(o.text, "frontmost: Calculator\nwindows: none\nfocused: none\nselected text: none\ntree:")
        XCTAssertEqual(o.keptCount, 0)
    }

    // MARK: id and label map

    func testEveryIdRoundTripsToItsElement() {
        let t = FakeTree()
        let a = t.add("AXButton", "A")
        let b = t.add("AXLink", "B")
        let c = t.add("AXStaticText", "C")
        let o = build(t, windows: [t.window("W", children: [a, b, c])])
        XCTAssertEqual(o.element(forID: "e1"), a)
        XCTAssertEqual(o.element(forID: "e2"), b)
        XCTAssertEqual(o.element(forID: "e3"), c)
        XCTAssertNil(o.element(forID: "e4"))
        XCTAssertNil(o.element(forID: "e0"))
        XCTAssertNil(o.element(forID: "x1"))
    }

    func testLabelResolutionUniqueAmbiguousMissing() {
        let t = FakeTree()
        let displays = t.add("AXRow", "Displays")
        let one = t.add("AXButton", "Add")
        let two = t.add("AXButton", "Add")
        let cased = t.add("AXButton", "add")
        let spaced = t.add("AXButton", "Night  Shift")
        let o = build(t, windows: [t.window("W", children: [displays, one, two, cased, spaced])])
        XCTAssertEqual(o.element(forLabel: "Displays"), .found(displays))
        XCTAssertEqual(o.element(forLabel: "Add"), .ambiguous(2))
        XCTAssertEqual(o.element(forLabel: "add"), .found(cased))
        XCTAssertEqual(o.element(forLabel: "Night Shift"), .found(spaced))
        XCTAssertEqual(o.element(forLabel: " Night\nShift "), .found(spaced))
        XCTAssertEqual(o.element(forLabel: "Missing"), .missing)
        XCTAssertEqual(o.element(forLabel: ""), .missing)
    }
    // MARK: Withheld windows

    func testSecretsAppIsNotReadAtAll() {
        let tree = FakeTree()
        let button = tree.add("AXButton", "Reveal password")
        let win = tree.window("Vault", children: [button])
        let o = CommandObservation.build(source: tree, appName: "1Password", windows: [win], focusedWindow: win,
                                         focusedElement: nil, selectedText: "secret", bundleID: "com.1password.1password",
                                         now: { 0 })
        XCTAssertEqual(o.text, "window withheld: private")
        XCTAssertEqual(tree.reads, 0, "a secrets app is not read")
        XCTAssertEqual(o.keptCount, 0)
        XCTAssertNil(o.element(forID: "e1"))
        XCTAssertNil(o.role(forID: "e1"))
    }

    /// Mutation: building the withheld observation with `withheldLine` instead of `withheldText(bundleID:)` -> RED.
    func testSystemConsentAlertIsNotReadAndSaysToAskThePerson() {
        let tree = FakeTree()
        let allow = tree.add("AXButton", "Allow")
        let win = tree.window("", children: [allow])
        let o = CommandObservation.build(source: tree, appName: "UserNotificationCenter", windows: [win], focusedWindow: win,
                                         focusedElement: nil, selectedText: nil,
                                         bundleID: "com.apple.UserNotificationCenter", now: { 0 })
        XCTAssertEqual(o.text, ConfirmPolicy.systemPromptLine)
        XCTAssertEqual(tree.reads, 0)
        XCTAssertNil(o.element(forID: "e1"))
    }

    func testPrivateBrowsingWindowReturnsOnlyTheWithheldLine() {
        let tree = FakeTree()
        let button = tree.add("AXButton", "Pay")
        let win = tree.window("Bank - Private Browsing", children: [button])
        let o = CommandObservation.build(source: tree, appName: "Safari", windows: [win], focusedWindow: win,
                                         focusedElement: nil, selectedText: "iban", bundleID: "com.apple.Safari", now: { 0 })
        XCTAssertEqual(o.text, "window withheld: private")
        XCTAssertEqual(tree.reads, 1, "only the window's title was read")
        XCTAssertEqual(o.keptCount, 0)
    }

    func testPrivateTitleIsRedactedInTheHeaderOfAnotherWindow() {
        let tree = FakeTree()
        let normal = tree.window("Docs", children: [tree.add("AXButton", "Save")])
        let privateWindow = tree.window("Частный доступ", children: [])
        let o = build(tree, windows: [normal, privateWindow], focusedWindow: normal)
        XCTAssertTrue(o.text.contains("windows: \"Docs\"; \"[private]\""), o.text)
        XCTAssertFalse(o.text.contains("Частный"))
    }

    func testRolesAreKeptForTheExecutor() {
        let tree = FakeTree()
        let field = tree.add("AXSecureTextField", "Password")
        let o = build(tree, windows: [tree.window("Login", children: [field])])
        // AXSecureTextField is not an actionable role but it has a label, so it is kept with its role.
        XCTAssertEqual(o.role(forID: "e1"), "AXSecureTextField")
    }

    // MARK: near labels and the skeleton

    func testNearLabelsRankPrefixAndEditDistanceFoldingCaseAndYo() {
        let tree = FakeTree()
        let a = tree.add("AXButton", "Open")
        let b = tree.add("AXButton", "Opened file")
        let c = tree.add("AXButton", "Cancel")
        let d = tree.add("AXButton", "Ёлка")
        let one = tree.add("AXButton", "O")
        let w = tree.window("W", children: [a, b, c, d, one])
        let o = build(tree, windows: [w], focusedWindow: w)
        XCTAssertEqual(o.nearLabels(to: "ope", limit: 3), ["Open", "Opened file"])
        XCTAssertEqual(o.nearLabels(to: "opne", limit: 3), ["Open"])
        XCTAssertEqual(o.nearLabels(to: "елка", limit: 3), ["Ёлка"])
        XCTAssertEqual(o.nearLabels(to: "zzzzzz", limit: 3), [])
        XCTAssertEqual(o.nearLabels(to: "ope", limit: 1), ["Open"], "the limit holds")
    }

    func testTheSkeletonExistsOnlyWhenTheWalkWasCutAndTracksTheFocusedValue() {
        func make(value: String, cut: Bool) -> CommandObservation<Int> {
            let tree = FakeTree()
            let field = tree.add("AXTextField", "Search", value: value)
            let other = tree.add("AXButton", "Go")
            let w = tree.window("Main", children: [field, other])
            return build(tree, windows: [w], focusedWindow: w, focused: field,
                         limits: CommandObservationLimits(seconds: 1, nodes: cut ? 2 : 100))
        }
        XCTAssertNil(make(value: "a", cut: false).skeleton)
        let a = make(value: "a", cut: true), a2 = make(value: "a", cut: true), b = make(value: "b", cut: true)
        XCTAssertNotNil(a.skeleton)
        XCTAssertEqual(a.skeleton, a2.skeleton)
        XCTAssertNotEqual(a.skeleton, b.skeleton)
    }
}

/// The wake that makes a Chromium/Electron app publish its tree before it is read.
final class AXTreeWakeTests: XCTestCase {
    private final class Fake: AXAppAttributes {
        var log: [String] = []
        var value: AXAttributeValue = .bool(false)
        var writeError: Int32 = 0
        func read(_ name: String) -> AXAttributeValue { log.append("read \(name)"); return value }
        func write(_ name: String, _ value: Bool) -> Int32 { log.append("write \(name)=\(value)"); return writeError }
    }

    private func app(_ id: String) -> AppIdentity { AppIdentity(bundleID: id, list: { _ in [] }) }

    func testSwitchesAChromiumTreeOnAndLeavesItOn() {
        let f = Fake()
        XCTAssertTrue(AXTreeWake.ensure(identity: app("com.google.Chrome"), attributes: f, assistiveTechOn: false))
        XCTAssertEqual(f.log, ["read AXEnhancedUserInterface", "write AXEnhancedUserInterface=true"])
    }

    func testElectronThatCannotBeReadIsSwitchedOn() {
        let f = Fake()
        f.value = .unsupported
        XCTAssertTrue(AXTreeWake.ensure(identity: app("com.microsoft.VSCode"), attributes: f, assistiveTechOn: false))
        XCTAssertEqual(f.log.last, "write AXManualAccessibility=true")
    }

    func testNothingIsWrittenForOtherAppsAssistiveTechOrAnAlreadyOnOrUnreadableValue() {
        let off = Fake()
        XCTAssertFalse(AXTreeWake.ensure(identity: app("com.apple.calculator"), attributes: off, assistiveTechOn: false))
        XCTAssertFalse(AXTreeWake.ensure(identity: app("com.google.Chrome"), attributes: off, assistiveTechOn: true))
        XCTAssertEqual(off.log, [])
        let on = Fake()
        on.value = .bool(true)
        XCTAssertFalse(AXTreeWake.ensure(identity: app("com.google.Chrome"), attributes: on, assistiveTechOn: false))
        let broken = Fake()
        broken.value = .error(-25204)
        XCTAssertFalse(AXTreeWake.ensure(identity: app("com.google.Chrome"), attributes: broken, assistiveTechOn: false))
        XCTAssertEqual(on.log + broken.log, ["read AXEnhancedUserInterface", "read AXEnhancedUserInterface"])
    }

    func testAFailedWriteIsNotReportedAsWoken() {
        let f = Fake()
        f.writeError = -25205
        XCTAssertFalse(AXTreeWake.ensure(identity: app("com.google.Chrome"), attributes: f, assistiveTechOn: false))
    }
}
