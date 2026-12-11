import 'package:fl_clash/common/common.dart';
import 'package:fl_clash/enum/enum.dart';
import 'package:fl_clash/features/form/form.dart';
import 'package:fl_clash/l10n/l10n.dart';
import 'package:fl_clash/models/models.dart';
import 'package:fl_clash/providers/config.dart';
import 'package:fl_clash/providers/mitm.dart';
import 'package:fl_clash/ui/icons/icons.dart';
import 'package:fl_clash/views/config/mitm_modules.dart';
import 'package:fl_clash/widgets/widgets.dart';
import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

/// The lists the Rewrite page edits, in the order it shows them.
const _rewriteLists = [
  MitmList.urlRewrite,
  MitmList.headerRewrite,
  MitmList.bodyRewrite,
  MitmList.script,
];

String _listTitle(AppLocalizations appLocalizations, MitmList list) =>
    switch (list) {
      MitmList.urlRewrite => appLocalizations.urlRewrite,
      MitmList.headerRewrite => appLocalizations.headerRewrite,
      MitmList.bodyRewrite => appLocalizations.bodyRewrite,
      MitmList.script => appLocalizations.script,
      _ => list.key,
    };

void _saveLines(WidgetRef ref, MitmList list, List<String> lines) {
  ref
      .read(patchClashConfigProvider.notifier)
      .update(
        (state) => state.copyWith(
          mitm: switch (list) {
            MitmList.urlRewrite => state.mitm.copyWith(urlRewrite: lines),
            MitmList.headerRewrite => state.mitm.copyWith(headerRewrite: lines),
            MitmList.bodyRewrite => state.mitm.copyWith(bodyRewrite: lines),
            MitmList.script => state.mitm.copyWith(script: lines),
            _ => state.mitm,
          },
        ),
      );
}

String _countLabel(AppLocalizations appLocalizations, int count, int invalid) =>
    switch ((count, invalid)) {
      (0, _) => appLocalizations.none,
      (_, 0) => appLocalizations.itemsCount(count),
      _ => appLocalizations.invalidOfCount(invalid, count),
    };

class MitmRewriteItem extends ConsumerWidget {
  const MitmRewriteItem({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final appLocalizations = context.appLocalizations;
    final count = ref.watch(
      patchClashConfigProvider.select(
        (state) =>
            state.mitm.urlRewrite.length +
            state.mitm.headerRewrite.length +
            state.mitm.bodyRewrite.length +
            state.mitm.script.length,
      ),
    );
    final invalid = ref.watch(
      mitmOwnIssuesProvider.select((state) {
        final issues = state.value;
        if (issues == null) {
          return 0;
        }
        var invalid = 0;
        for (final list in _rewriteLists) {
          invalid += issues[list]?.length ?? 0;
        }
        return invalid;
      }),
    );
    return ListItem.open(
      leading: const GlyphIcon(AppGlyphs.compose),
      title: Text(appLocalizations.rewrite),
      subtitle: Text(_countLabel(appLocalizations, count, invalid)),
      widget: const MitmRewriteView(),
    );
  }
}

class MitmRewriteView extends ConsumerWidget {
  const MitmRewriteView({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final appLocalizations = context.appLocalizations;
    return Scaffold(
      title: appLocalizations.rewrite,
      body: ListView(
        padding: context.listInsets.page().copyWith(
          top: context.contentTopPadding,
          bottom: 16 + context.bottomInset,
        ),
        children: [
          generateSection(
            items: [
              for (final list in _rewriteLists.take(3))
                _MitmRuleListItem(list: list),
            ],
          ),
          generateSection(
            title: appLocalizations.script,
            last: true,
            items: [
              ConfigToggleItem(
                title: (l) => l.scriptExecution,
                selector: patchClashConfigProvider.select(
                  (state) => state.mitm.scriptEnable,
                ),
                onChanged: (ref, value) => ref
                    .read(patchClashConfigProvider.notifier)
                    .update(
                      (state) => state.copyWith(
                        mitm: state.mitm.copyWith(scriptEnable: value),
                      ),
                    ),
              ),
              const _MitmRuleListItem(list: MitmList.script),
            ],
          ),
        ],
      ),
    );
  }
}

class _MitmRuleListItem extends ConsumerWidget {
  const _MitmRuleListItem({required this.list});

  final MitmList list;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final appLocalizations = context.appLocalizations;
    final title = _listTitle(appLocalizations, list);
    final count = ref.watch(
      patchClashConfigProvider.select(
        (state) => state.mitm.linesOf(list).length,
      ),
    );
    final invalid = ref.watch(mitmListIssuesProvider(list)).value?.length ?? 0;
    return ListItem.open(
      title: Text(title),
      subtitle: Text(_countLabel(appLocalizations, count, invalid)),
      widget: _MitmRuleListView(list: list),
    );
  }
}

class _MitmRuleListView extends ConsumerWidget {
  const _MitmRuleListView({required this.list});

  final MitmList list;

  List<String> _linesOf(WidgetRef ref) =>
      ref.read(patchClashConfigProvider).mitm.linesOf(list);

  Future<void> _handleAddOrUpdate(
    BuildContext context,
    WidgetRef ref, [
    String? line,
  ]) async {
    final res = await showListEntryDialog(
      context,
      entries: _linesOf(ref),
      entry: line,
      valueLabel: _listTitle(context.appLocalizations, list),
    );
    if (res == null || !context.mounted) {
      return;
    }
    final current = _linesOf(ref);
    _saveLines(
      ref,
      list,
      line == null
          ? [...current, res]
          : [for (final item in current) item == line ? res : item],
    );
  }

  Future<void> _handleQuickEdit(BuildContext context, WidgetRef ref) {
    return showListQuickEdit(
      context,
      title: _listTitle(context.appLocalizations, list),
      items: _linesOf(ref),
      onChanged: (lines) => _saveLines(ref, list, lines),
    );
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final title = _listTitle(context.appLocalizations, list);
    final issues = ref.watch(mitmListIssuesProvider(list)).value ?? const {};
    final errorStyle = TextStyle(color: context.colorScheme.error);
    return ListEditorPage<String, String>(
      title: title,
      idOf: (line) => line,
      itemsOf: (ref) => ref.watch(
        patchClashConfigProvider.select((state) => state.mitm.linesOf(list)),
      ),
      itemBuilder:
          (context, ref, line, index, isEditing, isSelected, onToggleSelected) {
            final issue = issues[line];
            final row = SelectedDecorationListItem(
              title: Text(line),
              subtitle: issue == null ? null : Text(issue, style: errorStyle),
              invalid: issue != null,
              isEditing: isEditing,
              isSelected: isSelected,
              onSelected: onToggleSelected,
              onPressed: () => _handleAddOrUpdate(context, ref, line),
            );
            if (list == MitmList.script && !isEditing) {
              final run = mitmRunScriptItem(ref, line);
              if (run != null) {
                return ContextMenuRegion(menuItems: [run], child: row);
              }
            }
            return row;
          },
      onReorder: (oldIndex, newIndex) => _saveLines(
        ref,
        list,
        _linesOf(ref).copyAndReorder(oldIndex, newIndex),
      ),
      onAdd: () => _handleAddOrUpdate(context, ref),
      onQuickEdit: () => _handleQuickEdit(context, ref),
      onDelete: (lines) => _saveLines(ref, list, [
        for (final line in _linesOf(ref))
          if (!lines.contains(line)) line,
      ]),
      searchFieldsOf: (line) => [line],
      emptyLabel: context.appLocalizations.nullTip(title),
    );
  }
}
