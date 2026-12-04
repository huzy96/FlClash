import 'dart:math';

import 'package:fl_clash/common/common.dart';
import 'package:fl_clash/enum/enum.dart';
import 'package:fl_clash/models/models.dart';
import 'package:fl_clash/providers/providers.dart';
import 'package:fl_clash/ui/icons/icons.dart';
import 'package:fl_clash/widgets/widgets.dart';
import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'card.dart';
import 'common.dart';
import 'unfold.dart';

const _headerInset = 10.0;
const _headerButtonInset = 4.0;
const _liftDistance = 16.0;
const _groupMinWidth = 360.0;
const _groupMaxColumns = 3;
const _lastRowGrowth = _headerInset - proxyGridSpacing;

class ProxiesListView extends ConsumerStatefulWidget {
  const ProxiesListView({super.key});

  @override
  ConsumerState<ProxiesListView> createState() => _ProxiesListViewState();
}

class _ProxiesListViewState extends ConsumerState<ProxiesListView>
    with TickerProviderStateMixin {
  late final ScrollController _controller;
  late final AnimationController _allNodesFold;
  late final AnimationController _strategiesFold;
  int _columns = 1;
  int _groupColumns = 1;
  double _gap = 0;

  @override
  void initState() {
    super.initState();
    _controller = sheetScrollController(context);
    _allNodesFold = AnimationController(vsync: this, value: 1);
    _strategiesFold = AnimationController(vsync: this, value: 0);
    for (final controller in [_allNodesFold, _strategiesFold]) {
      controller.addStatusListener((_) => setState(() {}));
    }
  }

  @override
  void dispose() {
    _allNodesFold.dispose();
    _strategiesFold.dispose();
    _controller.dispose();
    super.dispose();
  }

  bool get _allNodesExpanded => _allNodesFold.value > 0;
  bool get _strategiesExpanded => _strategiesFold.value > 0;

  void _toggleAllNodes() {
    UnfoldMotion.run(
      _allNodesFold,
      open: !_allNodesExpanded,
      animate: !context.disableAnimations,
    );
  }

  void _toggleStrategies() {
    UnfoldMotion.run(
      _strategiesFold,
      open: !_strategiesExpanded,
      animate: !context.disableAnimations,
    );
  }

  void _handleChange(String groupName) {
    _autoScrollToGroup(groupName);
    final tempUnfoldSet = Set<String>.from(ref.read(unfoldSetProvider));
    if (!tempUnfoldSet.remove(groupName)) {
      tempUnfoldSet.add(groupName);
    }
    ref
        .read(proxiesActionProvider.notifier)
        .updateCurrentUnfoldSet(tempUnfoldSet);
  }

  GroupOffsets _getGroupOffsets() {
    final state = ref.read(proxiesListStateProvider);
    final groups = _strategiesExpanded
        ? state.groups
        : state.groups
            .where((group) => group.type == GroupType.Selector)
            .toList();
    final offsets = <double>[];
    final rowExtent = getRowExtent(state.proxyCardType);
    final columnOffsets = List.filled(_groupColumns, 0.0);
    for (final (index, group) in groups.indexed) {
      final column = index % _groupColumns;
      offsets.add(columnOffsets[column]);
      columnOffsets[column] += listHeaderHeight + _gap;
      if (state.currentUnfoldSet.contains(group.name)) {
        final rowCount = (group.all.length + _columns - 1) ~/ _columns;
        columnOffsets[column] += _rowsExtent(rowCount, rowExtent);
      }
    }
    return GroupOffsets(groups, offsets);
  }

  double _getGroupOffset(String groupName) {
    if (!_controller.hasClients || _controller.position.maxScrollExtent == 0) {
      return 0;
    }
    return _getGroupOffsets().offsetOf(groupName);
  }

  void _scrollToMakeVisibleWithPadding({
    required double containerHeight,
    required double pixels,
    required double start,
    required double end,
    double padding = 24,
  }) {
    final visibleStart = pixels;
    final visibleEnd = pixels + containerHeight;

    final isElementVisible = start >= visibleStart && end <= visibleEnd;
    if (isElementVisible) {
      return;
    }

    double targetScrollOffset;

    if (end <= visibleStart) {
      targetScrollOffset = start;
    } else if (start >= visibleEnd) {
      targetScrollOffset = end - containerHeight + padding;
    } else {
      final visibleTopPart = end - visibleStart;
      final visibleBottomPart = visibleEnd - start;
      if (visibleTopPart.abs() >= visibleBottomPart.abs()) {
        targetScrollOffset = end - containerHeight + padding;
      } else {
        targetScrollOffset = start;
      }
    }

    targetScrollOffset = targetScrollOffset.clamp(
      _controller.position.minScrollExtent,
      _controller.position.maxScrollExtent,
    );

    _controller.jumpTo(targetScrollOffset);
  }

  void _autoScrollToGroup(String groupName) {
    final pixels = _controller.position.pixels;
    final offset = _getGroupOffset(groupName);
    _scrollToMakeVisibleWithPadding(
      containerHeight: max(
        _controller.position.viewportDimension - context.contentTopPadding,
        0,
      ),
      pixels: pixels,
      start: offset,
      end: offset + listHeaderHeight,
    );
  }

  void _scrollToGroupSelected(String groupName) {
    final cardType = ref.read(proxiesListStateProvider).proxyCardType;
    final proxies = ref
        .read(proxiesListStateProvider)
        .groups
        .getGroup(groupName)
        ?.all;
    if (proxies == null) {
      return;
    }
    final rowOffset = selectedRowOffset(
      proxies: proxies,
      selectedProxyName: ref.read(selectedProxyNameProvider(groupName)),
      columns: _columns,
      rowExtent: getRowExtent(cardType),
    );
    if (rowOffset == null) {
      return;
    }
    animateScrollTo(_controller, _getGroupOffset(groupName) + rowOffset);
  }

  @override
  Widget build(BuildContext context) {
    final appLocalizations = context.appLocalizations;
    return Consumer(
      builder: (_, ref, _) {
        final groups = ref.watch(
          proxiesListStateProvider.select((state) => state.groups),
        );
        final cardType = ref.watch(
          proxiesListStateProvider.select((state) => state.proxyCardType),
        );
        ref.watch(themeSettingProvider.select((state) => state.textScale));
        final viewMode = ref.watch(viewModeProvider);
        final proxiesLayout = ref.watch(
          proxiesStyleSettingProvider.select((state) => state.layout),
        );
        final isSearching = ref.watch(
          queryProvider(
            QueryTag.proxies,
          ).select((query) => SearchQuery(query).isNotEmpty),
        );
        return NullStatusSwitcher(
          isEmpty: groups.isEmpty,
          isSearching: isSearching,
          nullStatus: NullStatus(
            illustration: NullStatusIllustration.proxies,
            label: appLocalizations.nullTip(appLocalizations.proxies),
          ),
          child: WidthBuilder(
            builder: (_, maxWidth) {
              final gap = cardSpacingOf(context, viewMode);
              final margin = context.listInsets.margin;
              final width = max(maxWidth - margin * 2, 0.0);
              final groupColumns = viewMode == ViewMode.mobile
                  ? 1
                  : ((width + gap) / (_groupMinWidth + gap)).floor().clamp(
                      1,
                      _groupMaxColumns,
                    );
              final groupWidth =
                  (width - gap * (groupColumns - 1)) / groupColumns;
              final columns = getProxiesColumns(
                max(groupWidth - _headerInset * 2, 0),
                proxiesLayout,
              );
              _columns = columns;
              _groupColumns = groupColumns;
              _gap = gap;
              Widget buildGroup(Group group) => _GroupSliver(
                key: _GroupSliverKey(group.name),
                group: group,
                columns: columns,
                cardType: cardType,
                gap: gap,
                onChange: _handleChange,
                onScrollToSelected: _scrollToGroupSelected,
              );
              return Scrollbar(
                controller: _controller,
                thumbVisibility: true,
                child: CustomScrollView(
                  key: proxiesListStoreKey,
                  controller: _controller,
                  slivers: [
                    PinnedHeaderSliver(
                      child: SizedBox(height: context.contentTopPadding),
                    ),
                    SliverPadding(
                      padding: EdgeInsets.symmetric(horizontal: margin),
                      sliver: _AllNodesSliver(
                        groups: groups,
                        columns: getProxiesColumns(
                          max(width - _headerInset * 2, 0),
                          proxiesLayout,
                        ),
                        cardType: cardType,
                        unfold: _allNodesFold,
                        isExpand: _allNodesExpanded,
                        unfolded: _allNodesFold.isCompleted,
                        onToggle: _toggleAllNodes,
                      ),
                    ),
                    SliverPadding(
                      padding: EdgeInsets.only(
                        left: margin,
                        right: margin,
                        top: gap,
                      ),
                      sliver: _CustomStrategiesSliver(
                        groups: groups,
                        groupColumns: groupColumns,
                        gap: gap,
                        buildGroup: buildGroup,
                        unfold: _strategiesFold,
                        isExpand: _strategiesExpanded,
                        unfolded: _strategiesFold.isCompleted,
                        onToggle: _toggleStrategies,
                      ),
                    ),
                    SliverToBoxAdapter(
                      child: SizedBox(height: 16 + context.bottomInset),
                    ),
                  ],
                ),
              );
            },
          ),
        );
      },
    );
  }
}

double _rowsExtent(int rowCount, double rowExtent) =>
    rowCount == 0 ? 0 : rowCount * rowExtent + _lastRowGrowth;

class _GroupSliverKey extends ValueKey<String> {
  const _GroupSliverKey(super.value);
}

/// Watches only its own group's fold state, so folding one group leaves the
/// cards of every other group untouched, and keeps its rows sliver while the
/// inputs that shape it are equal.
class _GroupSliver extends ConsumerStatefulWidget {
  const _GroupSliver({
    super.key,
    required this.group,
    required this.columns,
    required this.cardType,
    required this.gap,
    required this.onChange,
    required this.onScrollToSelected,
  });

  final Group group;
  final int columns;
  final ProxyCardType cardType;
  final double gap;
  final void Function(String groupName) onChange;
  final void Function(String groupName) onScrollToSelected;

  @override
  ConsumerState<_GroupSliver> createState() => _GroupSliverState();
}

class _GroupSliverState extends ConsumerState<_GroupSliver>
    with SingleTickerProviderStateMixin {
  Widget? _rows;
  (double, double)? _rowsShape;
  double _rowExtent = 0;
  late final _controller = AnimationController(
    vsync: this,
    value: ref.read(unfoldSetProvider).contains(widget.group.name) ? 1 : 0,
  );

  @override
  void initState() {
    super.initState();
    _controller.addStatusListener((_) => setState(() {}));
    ref.listenManual(
      unfoldSetProvider.select((state) => state.contains(widget.group.name)),
      (_, isExpand) => _handleUnfold(isExpand),
    );
  }

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  void _handleUnfold(bool isExpand) {
    UnfoldMotion.run(
      _controller,
      open: isExpand,
      animate: !context.disableAnimations,
    );
  }

  @override
  void didUpdateWidget(_GroupSliver oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.group != oldWidget.group ||
        widget.columns != oldWidget.columns ||
        widget.cardType != oldWidget.cardType) {
      _rows = null;
    }
  }

  Widget _buildCard(Proxy proxy) {
    final group = widget.group;
    final cardType = widget.cardType;
    return MemoBuilder(
      inputs: [proxy, group.name, group.type, group.testUrl, cardType],
      builder: (context) => SurfaceScope(
        level: context.raisedSurfaceLevel,
        child: Padding(
          padding: const EdgeInsets.only(bottom: proxyGridSpacing),
          child: ProxyCard(
            key: ValueKey('${group.name}.${proxy.name}'),
            testUrl: group.testUrl,
            type: cardType,
            groupType: group.type,
            proxy: proxy,
            groupName: group.name,
          ),
        ),
      ),
    );
  }

  /// Rows past the [count] the unfolding shows stay hidden until it settles,
  /// and build one after another behind the ones it shows.
  Widget _buildRows(double extent, double unfoldingExtent, int count) {
    final proxies = widget.group.all;
    final columns = widget.columns;
    return SliverPadding(
      padding: const EdgeInsets.symmetric(horizontal: _headerInset),
      sliver: SliverGrid(
        gridDelegate: SliverGridDelegateWithFixedCrossAxisCount(
          crossAxisCount: columns,
          crossAxisSpacing: 8,
          mainAxisExtent: extent,
        ),
        delegate: SliverChildBuilderDelegate(
          (context, index) {
            final row = index ~/ columns;
            final proxy = proxies[index];
            return UnfoldRow(
              key: ValueKey(proxy.name),
              motion: _controller,
              buildAfter: row < count
                  ? max(0.0, 1 - (row + 1) * extent / unfoldingExtent)
                  : min(0.6 + 0.1 * (row - count), 0.95),
              builder: (_) => _buildCard(proxy),
            );
          },
          childCount: proxies.length,
          addAutomaticKeepAlives: false,
          findChildIndexCallback: proxyIndexFinder(proxies),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final groupName = widget.group.name;
    final isExpand = ref.watch(
      unfoldSetProvider.select((state) => state.contains(groupName)),
    );
    final unfolded = _controller.isCompleted;
    Widget? rows;
    if (!_controller.isDismissed && widget.group.all.isNotEmpty) {
      final extent = getRowExtent(widget.cardType);
      final columns = widget.columns;
      final rowCount = (widget.group.all.length + columns - 1) ~/ columns;
      final visible = min(
        rowCount.toDouble(),
        MediaQuery.sizeOf(context).height / extent,
      );
      final count = min(rowCount, visible.floor() + 1);
      final unfoldingExtent =
          count * extent + (count == rowCount ? _lastRowGrowth : 0);
      if (_rows == null || _rowsShape != (extent, unfoldingExtent)) {
        _rows = _buildRows(extent, unfoldingExtent, count);
        _rowsShape = (extent, unfoldingExtent);
      }
      if (unfolded) {
        _rowExtent = extent;
      }
      rows = UnfoldSliver(
        motion: _controller,
        unfoldingExtent: unfoldingExtent,
        reach: AppCorner.xl.ap(context),
        decoration: ShapeDecoration(
          color: context.raisedSurfaceLevel.colorOf(context.colorScheme),
          shape: AppShape.vertical(
            top: AppCorner.none,
            bottom: AppCorner.xl.ap(context),
          ),
        ),
        sliver: SliverMainAxisGroup(
          slivers: [
            _rows!,
            const SliverToBoxAdapter(child: SizedBox(height: _lastRowGrowth)),
          ],
        ),
      );
    } else {
      _rows = null;
    }
    Widget buildHeader({double floating = 0, double lift = 0}) => SizedBox(
      height: listHeaderHeight,
      child: ListHeader(
        enterAnimated: false,
        floating: floating,
        lift: lift,
        onScrollToSelected: widget.onScrollToSelected,
        key: ValueKey(groupName),
        isExpand: isExpand,
        unfolded: unfolded,
        unfold: _controller,
        group: widget.group,
        onChange: widget.onChange,
      ),
    );
    return SliverPadding(
      padding: EdgeInsets.only(bottom: widget.gap),
      sliver: SliverMainAxisGroup(
        slivers: [_buildPinnedHeader(isExpand, buildHeader), ?rows],
      ),
    );
  }

  /// Rounds the header and lifts it as its own rows scroll under it, and lets
  /// the shadow go before the end of the group pushes it out. The page color
  /// behind its upper half hides the rows that went under it, which would
  /// otherwise show around its top corners and above it. Every header is laid
  /// out on every pass, so one beyond the cache area builds nothing.
  Widget _buildPinnedHeader(
    bool isExpand,
    Widget Function({double floating, double lift}) buildHeader,
  ) {
    final columns = widget.columns;
    final rowCount = (widget.group.all.length + columns - 1) ~/ columns;
    final rowsExtent = isExpand ? _rowsExtent(rowCount, _rowExtent) : 0.0;
    final groupExtent =
        listHeaderHeight +
        (_controller.isDismissed
            ? 0.0
            : _rowsExtent(rowCount, getRowExtent(widget.cardType)));
    final coversRows = !_controller.isDismissed;
    (double, double, double, Color)? headerState;
    Widget? header;
    return SliverLayoutBuilder(
      builder: (context, constraints) {
        final beyondCache =
            constraints.remainingCacheExtent <= 0 ||
            constraints.scrollOffset + constraints.cacheOrigin >= groupExtent;
        final under = isExpand
            ? constraints.scrollOffset + constraints.overlap
            : 0.0;
        final state = beyondCache
            ? null
            : (
                (under / _liftDistance).clamp(0.0, 1.0),
                (min(under, rowsExtent - under) / _liftDistance).clamp(
                  0.0,
                  1.0,
                ),
                isExpand ? constraints.overlap : 0.0,
                context.surfaceLevel.colorOf(context.colorScheme),
              );
        if (header != null && state == headerState) {
          return header!;
        }
        headerState = state;
        if (state == null) {
          return header = PinnedHeaderSliver(
            child: SizedBox(height: listHeaderHeight),
          );
        }
        final (floating, lift, cover, pageColor) = state;
        return header = PinnedHeaderSliver(
          child: RepaintBoundary(
            child: Stack(
              clipBehavior: Clip.none,
              children: [
                if (coversRows)
                  Positioned(
                    top: -cover,
                    left: 0,
                    right: 0,
                    height: cover + listHeaderHeight / 2,
                    child: ColoredBox(color: pageColor),
                  ),
                buildHeader(floating: floating, lift: lift),
              ],
            ),
          ),
        );
      },
    );
  }
}

class ListHeader extends ConsumerWidget {
  final Group group;

  final Function(String groupName) onChange;
  final Function(String groupName) onScrollToSelected;
  final bool isExpand;

  /// Whether the rows have settled under the header, squaring its bottom.
  final bool unfolded;

  final bool enterAnimated;

  /// How far the group's own rows have scrolled under the pinned header, as a
  /// fraction of the distance that rounds its bottom corners.
  final double floating;

  /// The shadow that lifts the header off the rows under it.
  final double lift;

  final Animation<double> unfold;

  const ListHeader({
    super.key,
    this.enterAnimated = true,
    this.floating = 0,
    this.lift = 0,
    required this.group,
    required this.onChange,
    required this.onScrollToSelected,
    required this.isExpand,
    required this.unfolded,
    required this.unfold,
  });

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final groupName = group.name;
    final isDelayTesting = ref.watch(
      delayTestingGroupsProvider.select((state) => state.contains(groupName)),
    );
    final colorScheme = context.colorScheme;
    final level = floating > 0
        ? SurfaceLevel.floatingOf(colorScheme)
        : context.raisedSurfaceLevel;
    final radius = AppCorner.xl.ap(context);
    final card = Card(
      enterActionsOnRight: true,
      enterAnimated: enterAnimated,
      key: key,
      radius: radius - _headerButtonInset,
      fill: const Color(0x00000000),
      child: Padding(
        padding: const EdgeInsets.all(_headerInset - _headerButtonInset),
        child: Row(
          mainAxisAlignment: MainAxisAlignment.spaceBetween,
          children: [
            Flexible(
              child: Row(
                children: [
                  _GroupIcon(src: group.icon, name: groupName),
                  Flexible(child: _GroupSummary(groupName: groupName)),
                ],
              ),
            ),
            _GroupActions(
              isExpand: isExpand,
              unfold: unfold,
              isDelayTesting: isDelayTesting,
              groupType: group.type.name,
              onScrollToSelected: () {
                onScrollToSelected(groupName);
              },
              onDelayTest: () {
                ref
                    .read(proxiesActionProvider.notifier)
                    .delayTestPageGroup(groupName);
              },
              onToggle: () {
                onChange(groupName);
              },
            ),
          ],
        ),
      ),
      onPressed: () {
        onChange(groupName);
      },
    );
    return DecoratedBox(
      decoration: ShapeDecoration(
        color: level.colorOf(colorScheme),
        shape: AppShape.vertical(
          top: radius,
          bottom: unfolded ? radius * floating : radius,
        ),
        shadows: lift == 0 ? null : _floatingShadows(colorScheme, lift),
      ),
      child: Padding(
        padding: const EdgeInsets.all(_headerButtonInset),
        child: SurfaceScope(
          // Card fills one level above its scope.
          level: SurfaceLevel.values[level.index - 1],
          child: card,
        ),
      ),
    );
  }
}

List<BoxShadow> _floatingShadows(ColorScheme colorScheme, double lift) {
  final strength = colorScheme.brightness == Brightness.dark ? 3.0 : 1.0;
  return [
    BoxShadow(
      color: colorScheme.shadow.withValues(alpha: 0.08 * strength * lift),
      blurRadius: 16,
      offset: const Offset(0, 4),
    ),
    BoxShadow(
      color: colorScheme.shadow.withValues(alpha: 0.04 * strength * lift),
      blurRadius: 3,
      offset: const Offset(0, 1),
    ),
  ];
}

class _GroupIcon extends ConsumerWidget {
  const _GroupIcon({required this.src, required this.name});

  final String src;
  final String name;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final iconStyle = ref.watch(
      proxiesStyleSettingProvider.select((state) => state.iconStyle),
    );
    return switch (iconStyle) {
      ProxiesIconStyle.filled => LayoutBuilder(
        builder: (_, constraints) {
          return Container(
            margin: const EdgeInsets.only(right: 12),
            child: AspectRatio(
              aspectRatio: 1,
              child: Container(
                height: constraints.maxHeight,
                width: constraints.maxWidth,
                alignment: Alignment.center,
                padding: EdgeInsets.all(6.ap(context)),
                decoration: ShapeDecoration(
                  color: context.raisedSurfaceLevel.colorOf(
                    context.colorScheme,
                  ),
                  shape: AppShape.all(AppCorner.xl.ap(context) - _headerInset),
                ),
                clipBehavior: Clip.antiAlias,
                child: IconTheme.merge(
                  data: IconThemeData(
                    size: constraints.maxHeight - 12.ap(context),
                    color: context.colorScheme.onSurfaceVariant,
                  ),
                  child: CommonTargetIcon(
                    src: src,
                    fallback: GroupMonogram(name),
                  ),
                ),
              ),
            ),
          );
        },
      ),
      ProxiesIconStyle.plain => Container(
        margin: const EdgeInsets.only(left: 2, right: 10),
        child: LayoutBuilder(
          builder: (_, constraints) {
            return IconTheme.merge(
              data: IconThemeData(
                size: constraints.maxHeight,
                color: context.colorScheme.primary,
              ),
              child: CommonTargetIcon(src: src, fallback: GroupMonogram(name)),
            );
          },
        ),
      ),
      // Lines the title up with the proxy card names below, which sit at the
      // row inset plus the card padding.
      ProxiesIconStyle.hidden => const SizedBox(width: 4),
    };
  }
}

class _GroupSummary extends StatelessWidget {
  const _GroupSummary({required this.groupName});

  final String groupName;

  @override
  Widget build(BuildContext context) {
    return Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        EmojiText(
          groupName,
          maxLines: 1,
          overflow: TextOverflow.ellipsis,
          style: AppTextStyle.callout.of(context, emphasized: true),
        ),
        const SizedBox(height: 2),
        Flexible(flex: 1, child: _SelectedProxyName(groupName: groupName)),
      ],
    );
  }
}

class _SelectedProxyName extends ConsumerWidget {
  const _SelectedProxyName({required this.groupName});

  final String groupName;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final proxyName = ref
        .watch(selectedProxyNameProvider(groupName))
        .takeFirstValid([]);
    if (proxyName.isEmpty) {
      return const SizedBox.shrink();
    }
    return EmojiText(
      proxyName,
      maxLines: 1,
      overflow: TextOverflow.ellipsis,
      style: AppTextStyle.caption1.of(context, emphasized: true).toLight,
    );
  }
}

class _GroupActions extends StatelessWidget {
  const _GroupActions({
    required this.isExpand,
    required this.unfold,
    required this.isDelayTesting,
    required this.groupType,
    required this.onScrollToSelected,
    required this.onDelayTest,
    required this.onToggle,
  });

  final bool isExpand;
  final Animation<double> unfold;
  final bool isDelayTesting;
  final String groupType;
  final VoidCallback onScrollToSelected;
  final VoidCallback onDelayTest;
  final VoidCallback onToggle;

  @override
  Widget build(BuildContext context) {
    return TonalButtonTheme(
      size: TonalButtonSize.compact,
      child: Row(
        children: [
          if (isExpand)
            TonalButtonGroup(
              size: TonalButtonSize.compact,
              children: [
                IconButton(
                  tooltip: context.appLocalizations.scrollToSelected,
                  onPressed: onScrollToSelected,
                  iconSize: 19,
                  icon: const GlyphIcon(AppGlyphs.locate),
                ),
                IconButton(
                  tooltip: context.appLocalizations.delayTest,
                  onPressed: isDelayTesting ? null : onDelayTest,
                  icon: isDelayTesting
                      ? const ActivityIndicator(size: 24)
                      : const GlyphIcon(AppGlyphs.bolt),
                ),
              ],
            )
          else
            Text(
              groupType,
              style: AppTextStyle.caption1
                  .of(context, emphasized: true)
                  .toLight,
            ),
          const SizedBox(width: 6),
          ElasticPress(
            child: IconButton(
              tooltip: isExpand
                  ? context.appLocalizations.showLess
                  : context.appLocalizations.showMore,
              onPressed: onToggle,
              icon: RotationTransition(
                turns: unfold.drive(UnfoldMotion.chevronTurns),
                child: const GlyphIcon(Glyphs.caretDown, fill: 1),
              ),
            ),
          ),
        ],
      ),
    );
  }
}

/// A single source bucket: its provider name ('' for local nodes) and the
/// distinct nodes that came from it.
typedef _NodeSource = ({String name, List<Proxy> proxies});

/// Built-in adapters and nested proxy groups are selectable entries but not
/// nodes from a subscription or the local proxy list.
bool _isPlainNode(Proxy proxy) {
  final normalized = proxy.type.toLowerCase().replaceAll('-', '');
  if (GroupType.values.any(
    (type) =>
        type.name.toLowerCase() == normalized ||
        type.value.toLowerCase().replaceAll('-', '') == normalized,
  )) {
    return false;
  }
  return !_builtInProxyTypes.any((type) => type.toLowerCase() == normalized);
}

const _builtInProxyTypes = {
  'Direct',
  'Reject',
  'RejectDrop',
  'Pass',
  'PassRule',
  'Rematch',
  'Compatible',
  'Dns',
};

/// Collects every node in the current view, deduplicated by name and grouped
/// by provider, with local nodes last. This is a read-only roll-up: none of its
/// nodes carries a group name, so it cannot change any group's selection.
List<_NodeSource> _nodesBySource(List<Group> groups) {
  final byProvider = <String, List<Proxy>>{};
  final seen = <String>{};
  for (final group in groups) {
    for (final proxy in group.all) {
      if (!_isPlainNode(proxy) || !seen.add(proxy.name)) continue;
      final provider = proxy.providerName ?? '';
      byProvider.putIfAbsent(provider, () => []).add(proxy);
    }
  }
  final sources = <_NodeSource>[
    for (final entry in byProvider.entries)
      if (entry.key.isNotEmpty) (name: entry.key, proxies: entry.value),
  ];
  final local = byProvider[''];
  if (local != null && local.isNotEmpty) {
    sources.add((name: '', proxies: local));
  }
  return sources;
}

/// The read-only "all nodes" section. Its row shares the strategy group
/// header style and it is a sibling of "custom strategies": the sources here
/// and the strategy groups there sit at the same level.
class _AllNodesSliver extends StatelessWidget {
  const _AllNodesSliver({
    required this.groups,
    required this.columns,
    required this.cardType,
    required this.unfold,
    required this.isExpand,
    required this.unfolded,
    required this.onToggle,
  });

  final List<Group> groups;
  final int columns;
  final ProxyCardType cardType;
  final Animation<double> unfold;
  final bool isExpand;
  final bool unfolded;
  final VoidCallback onToggle;

  @override
  Widget build(BuildContext context) {
    final sources = _nodesBySource(groups);
    final total = sources.fold<int>(
      0,
      (sum, source) => sum + source.proxies.length,
    );
    return SliverMainAxisGroup(
      slivers: [
        SliverToBoxAdapter(
          child: SizedBox(
            height: listHeaderHeight,
            child: _SectionHeader(
              label: context.appLocalizations.allNodes,
              detail: '$total',
              icon: AppGlyphs.nodeGroup,
              isExpand: isExpand,
              unfolded: unfolded,
              unfold: unfold,
              onToggle: onToggle,
            ),
          ),
        ),
        if (!unfold.isDismissed) ...[
          if (sources.isEmpty)
            SliverToBoxAdapter(
              child: _AllNodesEmpty(colorScheme: context.colorScheme),
            )
          else
            for (final source in sources)
              _SourceSliver(
                key: ValueKey(source.name),
                source: source,
                columns: columns,
                cardType: cardType,
              ),
        ],
      ],
    );
  }
}

/// A section row that mirrors [ListHeader]'s surface, icon, title and chevron
/// without belonging to any strategy group.
class _SectionHeader extends StatelessWidget {
  const _SectionHeader({
    required this.label,
    required this.detail,
    required this.icon,
    required this.isExpand,
    required this.unfolded,
    required this.unfold,
    required this.onToggle,
  });

  final String label;
  final String detail;
  final Glyph icon;
  final bool isExpand;
  final bool unfolded;
  final Animation<double> unfold;
  final VoidCallback onToggle;

  @override
  Widget build(BuildContext context) {
    final colorScheme = context.colorScheme;
    final level = context.raisedSurfaceLevel;
    final radius = AppCorner.xl.ap(context);
    final card = Card(
      enterActionsOnRight: true,
      enterAnimated: false,
      radius: radius - _headerButtonInset,
      fill: const Color(0x00000000),
      onPressed: () => onToggle(),
      child: Padding(
        padding: const EdgeInsets.all(_headerInset - _headerButtonInset),
        child: Row(
          mainAxisAlignment: MainAxisAlignment.spaceBetween,
          children: [
            Flexible(
              child: Row(
                children: [
                  Container(
                    margin: const EdgeInsets.only(left: 2, right: 10),
                    child: IconTheme.merge(
                      data: IconThemeData(size: 20, color: colorScheme.primary),
                      child: GlyphIcon(icon, fill: 1),
                    ),
                  ),
                  Flexible(
                    child: Text(
                      label,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: AppTextStyle.callout.of(
                        context,
                        emphasized: true,
                      ),
                    ),
                  ),
                  const SizedBox(width: 8),
                  Text(
                    detail,
                    style: AppTextStyle.caption1
                        .of(context, emphasized: true)
                        .toLight,
                  ),
                ],
              ),
            ),
            const SizedBox(width: 6),
            ElasticPress(
              child: IconButton(
                tooltip: isExpand
                    ? context.appLocalizations.showLess
                    : context.appLocalizations.showMore,
                onPressed: onToggle,
                icon: RotationTransition(
                  turns: unfold.drive(UnfoldMotion.chevronTurns),
                  child: const GlyphIcon(Glyphs.caretDown, fill: 1),
                ),
              ),
            ),
          ],
        ),
      ),
    );
    return DecoratedBox(
      decoration: ShapeDecoration(
        color: level.colorOf(colorScheme),
        shape: AppShape.vertical(top: radius, bottom: radius),
      ),
      child: Padding(
        padding: const EdgeInsets.all(_headerButtonInset),
        child: SurfaceScope(
          level: SurfaceLevel.values[level.index - 1],
          child: card,
        ),
      ),
    );
  }
}

/// The sibling of "all nodes" that holds the strategy groups. Closed shows
/// only selectors, the user-facing choices; open also shows the URL-test and
/// other derived groups they draw from.
class _CustomStrategiesSliver extends StatelessWidget {
  const _CustomStrategiesSliver({
    required this.groups,
    required this.groupColumns,
    required this.gap,
    required this.buildGroup,
    required this.unfold,
    required this.isExpand,
    required this.unfolded,
    required this.onToggle,
  });

  final List<Group> groups;
  final int groupColumns;
  final double gap;
  final Widget Function(Group group) buildGroup;
  final Animation<double> unfold;
  final bool isExpand;
  final bool unfolded;
  final VoidCallback onToggle;

  @override
  Widget build(BuildContext context) {
    final shown = isExpand
        ? groups
        : groups.where((group) => group.type == GroupType.Selector).toList();
    return SliverMainAxisGroup(
      slivers: [
        SliverToBoxAdapter(
          child: SizedBox(
            height: listHeaderHeight,
            child: _SectionHeader(
              label: context.appLocalizations.customStrategies,
              detail: '${shown.length}',
              icon: AppGlyphs.layers,
              isExpand: isExpand,
              unfolded: unfolded,
              unfold: unfold,
              onToggle: onToggle,
            ),
          ),
        ),
        if (shown.isEmpty)
          SliverToBoxAdapter(
            child: _AllNodesEmpty(colorScheme: context.colorScheme),
          )
        else
          SliverPadding(
            padding: EdgeInsets.only(top: gap),
            sliver: groupColumns == 1
                ? SliverMainAxisGroup(slivers: shown.map(buildGroup).toList())
                : SliverCrossAxisGroup(
                    slivers: [
                      for (var column = 0; column < groupColumns; column++) ...[
                        if (column > 0)
                          SliverConstrainedCrossAxis(
                            maxExtent: gap,
                            sliver: const SliverToBoxAdapter(),
                          ),
                        SliverCrossAxisExpanded(
                          flex: 1,
                          sliver: SliverMainAxisGroup(
                            slivers: [
                              for (
                                var index = column;
                                index < shown.length;
                                index += groupColumns
                              )
                                buildGroup(shown[index]),
                            ],
                          ),
                        ),
                      ],
                    ],
                  ),
          ),
      ],
    );
  }
}

/// One provider (or the local bucket) of the roll-up. Each source owns its own
/// fold motion, matching how a real group unfolds, but its cards stay read-only.
class _SourceSliver extends ConsumerStatefulWidget {
  const _SourceSliver({
    super.key,
    required this.source,
    required this.columns,
    required this.cardType,
  });

  final _NodeSource source;
  final int columns;
  final ProxyCardType cardType;

  @override
  ConsumerState<_SourceSliver> createState() => _SourceSliverState();
}

class _SourceSliverState extends ConsumerState<_SourceSliver>
    with SingleTickerProviderStateMixin {
  late final _controller = AnimationController(vsync: this, value: 1);
  Widget? _rows;
  (double, double)? _rowsShape;

  @override
  void initState() {
    super.initState();
    _controller.addStatusListener((_) => setState(() {}));
  }

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  bool get _isExpand => _controller.value > 0;

  void _onToggle() {
    UnfoldMotion.run(
      _controller,
      open: !_isExpand,
      animate: !context.disableAnimations,
    );
  }

  Widget _buildRows(double extent, double unfoldingExtent, int count) {
    final proxies = widget.source.proxies;
    final columns = widget.columns;
    return SliverPadding(
      padding: const EdgeInsets.symmetric(horizontal: _headerInset),
      sliver: SliverGrid(
        gridDelegate: SliverGridDelegateWithFixedCrossAxisCount(
          crossAxisCount: columns,
          crossAxisSpacing: 8,
          mainAxisSpacing: proxyGridSpacing,
          mainAxisExtent: extent,
        ),
        delegate: SliverChildBuilderDelegate(
          (_, index) {
            final row = index ~/ columns;
            return UnfoldRow(
              key: ValueKey(proxies[index].name),
              motion: _controller,
              buildAfter: row < count
                  ? max(0.0, 1 - (row + 1) * extent / unfoldingExtent)
                  : min(0.6 + 0.1 * (row - count), 0.95),
              builder: (_) => _ReadOnlyNodeCard(
                proxy: proxies[index],
                type: widget.cardType,
              ),
            );
          },
          childCount: proxies.length,
          addAutomaticKeepAlives: false,
          findChildIndexCallback: proxyIndexFinder(proxies),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final proxies = widget.source.proxies;
    final extent = getRowExtent(widget.cardType);
    final columns = widget.columns;
    final rowCount = (proxies.length + columns - 1) ~/ columns;
    final visible = min(
      rowCount.toDouble(),
      MediaQuery.sizeOf(context).height / extent,
    );
    final count = min(rowCount, visible.floor() + 1);
    final unfoldingExtent =
        count * extent + (count == rowCount ? _lastRowGrowth : 0);

    Widget? rows;
    if (!_controller.isDismissed && proxies.isNotEmpty) {
      if (_rows == null || _rowsShape != (extent, unfoldingExtent)) {
        _rows = _buildRows(extent, unfoldingExtent, count);
        _rowsShape = (extent, unfoldingExtent);
      }
      rows = UnfoldSliver(
        motion: _controller,
        unfoldingExtent: unfoldingExtent,
        reach: AppCorner.xl.ap(context),
        decoration: ShapeDecoration(
          color: context.raisedSurfaceLevel.colorOf(context.colorScheme),
          shape: AppShape.vertical(
            top: AppCorner.none,
            bottom: AppCorner.xl.ap(context),
          ),
        ),
        sliver: SliverMainAxisGroup(
          slivers: [
            _rows!,
            const SliverToBoxAdapter(child: SizedBox(height: _lastRowGrowth)),
          ],
        ),
      );
    } else {
      _rows = null;
    }

    return SliverMainAxisGroup(
      slivers: [
        SliverToBoxAdapter(
          child: _SourceTitle(
            name: widget.source.name,
            count: proxies.length,
            unfold: _controller,
            onToggle: _onToggle,
          ),
        ),
        ?rows,
      ],
    );
  }
}

class _SourceTitle extends StatelessWidget {
  const _SourceTitle({
    required this.name,
    required this.count,
    required this.unfold,
    required this.onToggle,
  });

  final String name;
  final int count;
  final Animation<double> unfold;
  final VoidCallback onToggle;

  @override
  Widget build(BuildContext context) {
    final label = name.isEmpty ? context.appLocalizations.localNodes : name;
    return Padding(
      padding: const EdgeInsets.fromLTRB(_headerInset, 6, _headerInset, 6),
      child: Row(
        children: [
          Expanded(
            child: EmojiText(
              label,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: AppTextStyle.subheadline.of(context, emphasized: true),
            ),
          ),
          const SizedBox(width: 8),
          Text(
            '$count',
            style: AppTextStyle.caption1.of(context, emphasized: true).toLight,
          ),
          const SizedBox(width: 4),
          GestureDetector(
            behavior: HitTestBehavior.opaque,
            onTap: onToggle,
            child: SizedBox(
              width: 32,
              height: 32,
              child: Center(
                child: RotationTransition(
                  turns: unfold.drive(UnfoldMotion.chevronTurns),
                  child: const GlyphIcon(Glyphs.caretDown, fill: 1),
                ),
              ),
            ),
          ),
        ],
      ),
    );
  }
}

class _AllNodesEmpty extends StatelessWidget {
  const _AllNodesEmpty({required this.colorScheme});

  final ColorScheme colorScheme;

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.symmetric(
        vertical: 20,
        horizontal: _headerInset,
      ),
      child: Text(
        context.appLocalizations.nullTip(context.appLocalizations.proxies),
        style: AppTextStyle.footnote
            .of(context)
            .copyWith(color: colorScheme.onSurfaceVariant),
      ),
    );
  }
}

/// A node tile with no gesture or context menu at all. It deliberately omits
/// `groupName`, so it cannot feed a selection into any real group.
class _ReadOnlyNodeCard extends StatelessWidget {
  const _ReadOnlyNodeCard({required this.proxy, required this.type});

  final Proxy proxy;
  final ProxyCardType type;

  @override
  Widget build(BuildContext context) {
    final colorScheme = context.colorScheme;
    return DecoratedBox(
      decoration: ShapeDecoration(
        color: context.raisedSurfaceLevel.colorOf(colorScheme),
        shape: AppShape.all(AppCorner.lg.ap(context)),
      ),
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            EmojiText(
              proxy.name,
              maxLines: type == ProxyCardType.compact ? 1 : 2,
              overflow: TextOverflow.ellipsis,
              style: AppTextStyle.subheadline.of(context),
            ),
            const SizedBox(height: 8),
            Text(
              proxy.type,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: AppTextStyle.footnote.of(context).copyWith(
                color: colorScheme.onSurface.opacity80,
              ),
            ),
          ],
        ),
      ),
    );
  }
}
