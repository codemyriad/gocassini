import type { FormattersInitializer } from 'typesafe-i18n'
import type { Locales, Formatters } from './i18n-types.js'

import { formatCompactCount, formatCount } from './format.js'
import { PINNED_PLURAL } from './translations.js'

// Formatters a dictionary string names after a `|`: "{count:number|num}".
//
// They write a number in the reader's *locale* (format.ts's formatLocale()),
// which Nextcloud keeps apart from their language, so they ignore the
// `locale` typesafe-i18n hands in. A plural ({{meeting|meetings}}) still picks
// its form from the raw number and the language's plural rules.
//
// A formatter named "plural:<language>:<forms>" is a plural that
// translations.ts pinned to the language its string is written in: an English
// string shown in place of an untranslated Croatian one counts as English.
export const initFormatters: FormattersInitializer<Locales, Formatters> = () => {
	const formatters: Formatters = {
		// 1,234 in English, 1.234 in German.
		num: (value) => formatCount(value),
		// 7.5K in English: a large count shortened.
		compact: (value) => formatCompactCount(value),
	}

	return new Proxy(formatters, {
		get: (target, key, receiver) =>
			typeof key === 'string' && key.startsWith(PINNED_PLURAL)
				? pinnedPlural(key.slice(PINNED_PLURAL.length))
				: Reflect.get(target, key, receiver),
	})
}

const rulesByLanguage = new Map<string, Intl.PluralRules>()
const pinned = new Map<string, (value: unknown) => string>()

// pinnedPlural picks a form the way typesafe-i18n's own plural does (its
// core.mjs getPlural and parsePluralPart), but by the named language's rules:
// one form is the only one; two are one|other; three zero|one|other; six
// zero|one|two|few|many|other. A zero form wins at 0 in any language; few
// and many fall back to other; any other missing or empty form gives nothing
// ("item{{s}}" is "item" at 1). A boolean picks one (true) or other, and `??`
// stands for the raw value.
function pinnedPlural(spec: string): (value: unknown) => string {
	const cached = pinned.get(spec)
	if (cached) return cached
	const at = spec.indexOf(':')
	const language = spec.slice(0, at)
	let rules = rulesByLanguage.get(language)
	if (!rules) rulesByLanguage.set(language, (rules = new Intl.PluralRules(language)))
	const entries = decodeURIComponent(spec.slice(at + 1))
		.split('|')
		.map((entry) => entry.trim())
		.map((entry) => (entry && entry !== '0' ? entry : undefined))
	const [a, b, c, d, e, f] = entries
	const form =
		entries.length === 1
			? { other: a }
			: entries.length === 2
				? { one: a, other: b }
				: entries.length === 3
					? { zero: a, one: b, other: c }
					: { zero: a, one: b, two: c, few: d, many: e, other: f }
	const pick = (value: unknown): string | undefined => {
		if (typeof value === 'boolean') return value ? form.one : form.other
		const category = form.zero && value == 0 ? 'zero' : rules.select(Number(value))
		const own = (form as Record<string, string | undefined>)[category]
		return category === 'few' || category === 'many' ? (own ?? form.other) : own
	}
	const fn = (value: unknown) => (pick(value) || '').replace(/\?\?/g, String(value))
	pinned.set(spec, fn)
	return fn
}
