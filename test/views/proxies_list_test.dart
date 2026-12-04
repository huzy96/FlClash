import 'package:fl_clash/common/common.dart';
import 'package:fl_clash/enum/enum.dart';
import 'package:fl_clash/l10n/l10n.dart';
import 'package:fl_clash/models/models.dart';
import 'package:fl_clash/providers/providers.dart';
import 'package:fl_clash/state.dart';
import 'package:fl_clash/views/proxies/card.dart';
import 'package:fl_clash/views/proxies/common.dart';
import 'package:fl_clash/views/proxies/list.dart';
import 'package:fl_clash/views/views.dart';
import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:prism_ui/context.dart';
import 'package:prism_ui/scaffold.dart';

import '../helpers/test_app.dart';
import '../helpers/test_profiles.dart';

void main() {
  testWidgets('the list scrolls its rows under the bar, pinning the header '
      'at its foot', (tester) async {
    tester.view.physicalSize = const Size(500, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);

    final profile = Profile.normal().copyWith(
      currentGroupName: 'Selector',
      selectedMap: {'Selector': 'Proxy 1'},
      unfoldSet: {'Selector'},
    );
    final group = Group(
      name: 'Selector',
      type: GroupType.Selector,
      hidden: false,
      now: 'Proxy 1',
      all: List.generate(
        160,
        (index) => Proxy(name: 'Proxy $index', type: 'Direct'),
      ),
    );
    final container = ProviderContainer(
      overrides: [
        profilesProvider.overrideWith(() => TestProfiles([profile])),
        currentProfileIdProvider.overrideWithBuild((_, _) => profile.id),
        currentGroupsStateProvider.overrideWithValue(
          GroupsState(value: [group]),
        ),
        groupsProvider.overrideWithValue([group]),
      ],
    );
    addTearDown(container.dispose);
    globalState.container = container;
    container
        .read(viewSizeProvider.notifier)
        .update((_) => const Size(500, 1000));

    await tester.pumpWidget(
      UncontrolledProviderScope(
        container: container,
        child: const TestApp(child: ProxiesView()),
      ),
    );
    container
        .read(proxiesStyleSettingProvider.notifier)
        .update((state) => state.copyWith(type: ProxiesType.list));
    await tester.pump();

    final barBottom = tester.getRect(find.byType(AppBar)).bottom;
    final header = find.byType(ListHeader).first;
    final contentTop = tester.element(header).contentTopPadding;
    // The section rows now precede the groups; bring the first group header
    // to the bar before checking that it pins there.
    final position = tester
        .state<ScrollableState>(find.byType(Scrollable).first)
        .position;
    position.jumpTo(
      position.pixels + tester.getRect(header).top - contentTop,
    );
    await tester.pump();
    expect(tester.getRect(header).top, contentTop);

    await tester.drag(find.byType(ProxyCard).first, const Offset(0, -300));
    await tester.pump();

    expect(tester.getRect(find.byType(ListHeader)).top, contentTop);
    expect(
      find
          .byType(ProxyCard)
          .evaluate()
          .map((element) => tester.getRect(find.byWidget(element.widget))),
      contains(
        predicate<Rect>(
          (rect) => rect.top < barBottom && rect.bottom > 0,
          'a card under the bar',
        ),
      ),
    );
    expect(tester.takeException(), isNull);
  });

  testWidgets('builds only the headers near the view and pins a far one '
      'once its rows reach the bar', (tester) async {
    tester.view.physicalSize = const Size(500, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);

    final profile = Profile.normal().copyWith(unfoldSet: {'Far'});
    final groups = [
      for (var index = 0; index < 40; index++)
        Group(name: 'G$index', type: GroupType.Selector, hidden: false),
      Group(
        name: 'Far',
        type: GroupType.Selector,
        hidden: false,
        all: List.generate(
          160,
          (index) => Proxy(name: 'Proxy $index', type: 'Direct'),
        ),
      ),
    ];
    final container = ProviderContainer(
      overrides: [
        profilesProvider.overrideWith(() => TestProfiles([profile])),
        currentProfileIdProvider.overrideWithBuild((_, _) => profile.id),
        currentGroupsStateProvider.overrideWithValue(
          GroupsState(value: groups),
        ),
        groupsProvider.overrideWithValue(groups),
      ],
    );
    addTearDown(container.dispose);
    globalState.container = container;
    container
        .read(viewSizeProvider.notifier)
        .update((_) => const Size(500, 1000));

    await tester.pumpWidget(
      UncontrolledProviderScope(
        container: container,
        child: const TestApp(child: ProxiesView()),
      ),
    );
    container
        .read(proxiesStyleSettingProvider.notifier)
        .update((state) => state.copyWith(type: ProxiesType.list));
    await tester.pump();

    expect(
      find.byType(ListHeader, skipOffstage: false).evaluate().length,
      lessThan(groups.length ~/ 2),
    );

    final position = tester
        .state<ScrollableState>(find.byType(Scrollable).first)
        .position;
    position.jumpTo(position.maxScrollExtent - 1000);
    await tester.pump();

    final far = find.ancestor(
      of: find.text('Far'),
      matching: find.byType(ListHeader),
    );
    expect(tester.getRect(far).top, tester.element(far).contentTopPadding);
    expect(find.text('G0', skipOffstage: false), findsNothing);
    expect(tester.takeException(), isNull);
  });

  testWidgets('the all-nodes roll-up groups by provider and stays read-only',
      (tester) async {
    final profile = Profile.normal().copyWith(
      currentGroupName: 'Selector',
      selectedMap: {'Selector': 'Local 1'},
    );
    const group = Group(
      name: 'Selector',
      type: GroupType.Selector,
      hidden: false,
      all: [
        Proxy(name: 'Sub A', type: 'ss', providerName: 'sub-a'),
        Proxy(name: 'Sub B', type: 'ss', providerName: 'sub-b'),
        Proxy(name: 'Local 1', type: 'ss'),
        Proxy(name: 'DIRECT', type: 'Direct'),
        Proxy(name: 'Auto Select', type: 'Select'),
      ],
    );
    final container = ProviderContainer(
      overrides: [
        profilesProvider.overrideWith(() => TestProfiles([profile])),
        currentProfileIdProvider.overrideWithBuild((_, _) => profile.id),
        currentGroupsStateProvider.overrideWithValue(
          const GroupsState(value: [group]),
        ),
        groupsProvider.overrideWithValue(const [group]),
      ],
    );
    addTearDown(container.dispose);
    globalState.container = container;
    container
        .read(viewSizeProvider.notifier)
        .update((_) => const Size(500, 1000));

    await tester.pumpWidget(
      UncontrolledProviderScope(
        container: container,
        child: const TestApp(
          locale: Locale('en'),
          child: ProxiesView(),
        ),
      ),
    );
    container
        .read(proxiesStyleSettingProvider.notifier)
        .update((state) => state.copyWith(type: ProxiesType.list));
    await tester.pump();

    final l10n = lookupAppLocalizations(const Locale('en'));
    expect(find.text(l10n.allNodes), findsOneWidget);
    expect(find.text('sub-a'), findsOneWidget);
    expect(find.text('sub-b'), findsOneWidget);
    expect(find.text(l10n.localNodes), findsOneWidget);
    expect(find.text('Sub A'), findsWidgets);
    expect(find.text('Local 1'), findsWidgets);
    // Built-in adapters and nested groups are selectable but not nodes.
    expect(find.text('DIRECT'), findsNothing);
    expect(find.text('Auto Select'), findsNothing);

    // The roll-up's card has no gesture: tapping it must not change the
    // selection of the real group below.
    await tester.tap(find.text('Sub A').first);
    await tester.pump();
    expect(
      container.read(currentProfileProvider)?.selectedMap['Selector'],
      'Local 1',
    );
    expect(tester.takeException(), isNull);
  });

  testWidgets('custom strategies is a sibling section that folds derived '
      'groups', (tester) async {
    final profile = Profile.normal().copyWith(currentGroupName: 'Global');
    const groups = [
      Group(
        name: 'Global',
        type: GroupType.Selector,
        hidden: false,
        all: [Proxy(name: 'A', type: 'ss')],
      ),
      Group(
        name: 'Auto',
        type: GroupType.URLTest,
        hidden: false,
        all: [Proxy(name: 'B', type: 'ss')],
      ),
    ];
    final container = ProviderContainer(
      overrides: [
        profilesProvider.overrideWith(() => TestProfiles([profile])),
        currentProfileIdProvider.overrideWithBuild((_, _) => profile.id),
        currentGroupsStateProvider.overrideWithValue(
          const GroupsState(value: groups),
        ),
        groupsProvider.overrideWithValue(groups),
      ],
    );
    addTearDown(container.dispose);
    globalState.container = container;
    container
        .read(viewSizeProvider.notifier)
        .update((_) => const Size(500, 1000));

    await tester.pumpWidget(
      UncontrolledProviderScope(
        container: container,
        child: const TestApp(
          locale: Locale('en'),
          child: ProxiesView(),
        ),
      ),
    );
    container
        .read(proxiesStyleSettingProvider.notifier)
        .update((state) => state.copyWith(type: ProxiesType.list));
    await tester.pump();

    final l10n = lookupAppLocalizations(const Locale('en'));
    expect(find.text(l10n.allNodes), findsOneWidget);
    expect(find.text(l10n.customStrategies), findsOneWidget);
    // Closed: only the selector stays visible.
    expect(find.text('Global'), findsWidgets);
    expect(find.text('Auto'), findsNothing);

    await tester.tap(find.text(l10n.customStrategies));
    await tester.pumpAndSettle();
    // Open: the URL-test group joins it at the same level as the selectors.
    expect(find.text('Auto'), findsWidgets);
    expect(tester.takeException(), isNull);
  });

  testWidgets('collapsed sections keep a full group gap between them',
      (tester) async {
    final profile = Profile.normal().copyWith(currentGroupName: 'Selector');
    const group = Group(
      name: 'Selector',
      type: GroupType.Selector,
      hidden: false,
      all: [Proxy(name: 'A', type: 'ss')],
    );
    final container = ProviderContainer(
      overrides: [
        profilesProvider.overrideWith(() => TestProfiles([profile])),
        currentProfileIdProvider.overrideWithBuild((_, _) => profile.id),
        currentGroupsStateProvider.overrideWithValue(
          const GroupsState(value: [group]),
        ),
        groupsProvider.overrideWithValue(const [group]),
      ],
    );
    addTearDown(container.dispose);
    globalState.container = container;
    container
        .read(viewSizeProvider.notifier)
        .update((_) => const Size(500, 1000));

    await tester.pumpWidget(
      UncontrolledProviderScope(
        container: container,
        child: const TestApp(
          locale: Locale('en'),
          child: ProxiesView(),
        ),
      ),
    );
    container
        .read(proxiesStyleSettingProvider.notifier)
        .update((state) => state.copyWith(type: ProxiesType.list));
    await tester.pump();

    final l10n = lookupAppLocalizations(const Locale('en'));
    await tester.tap(find.text(l10n.allNodes));
    await tester.pumpAndSettle();

    Finder sectionHeader(String label) => find.ancestor(
          of: find.text(label),
          matching: find.byWidgetPredicate(
            (widget) => widget is SizedBox && widget.height == listHeaderHeight,
          ),
        ).first;
    final allNodes = sectionHeader(l10n.allNodes);
    final strategies = sectionHeader(l10n.customStrategies);
    final gap =
        tester.getRect(strategies).top - tester.getRect(allNodes).bottom;
    expect(
      gap,
      cardSpacingOf(tester.element(allNodes), container.read(viewModeProvider)),
    );
    expect(tester.takeException(), isNull);
  });
}
