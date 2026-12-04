use std::collections::BTreeSet;

use clap::{Command, CommandFactory};
use serde_json::Value;

use crate::Cli;

const CATALOG: &str = include_str!("../../../guildbotics/templates/member/catalog.json");

fn verify_catalog() -> anyhow::Result<()> {
    let grammar = gb_server::member::grammar();
    let commands = grammar
        .keys()
        .filter_map(|name| name.split_whitespace().next())
        .map(str::to_owned)
        .collect::<BTreeSet<_>>();
    let mut options = grammar
        .values()
        .flat_map(|entry| {
            entry
                .options
                .iter()
                .flat_map(|option| option.spelling.split('/'))
                .map(str::to_owned)
        })
        .collect::<BTreeSet<_>>();
    let cli = Cli::command();
    let run = cli.find_subcommand("run").expect("run CLI");
    // Agent instructions may use every long option of the run command.
    options.extend(
        run.get_arguments()
            .filter_map(|arg| arg.get_long())
            .map(|long| format!("--{long}")),
    );
    options.extend(["--help".to_owned(), "--workspace".to_owned()]);
    let catalog: Value = serde_json::from_str(CATALOG)?;
    for (field, actual) in [("member_commands", commands), ("options", options)] {
        let expected: BTreeSet<String> = serde_json::from_value(catalog[field].clone())?;
        anyhow::ensure!(
            expected == actual,
            "member/catalog.json {field} differs from the Rust CLI. Missing: {:?}; obsolete: {:?}",
            actual.difference(&expected).collect::<Vec<_>>(),
            expected.difference(&actual).collect::<Vec<_>>(),
        );
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn member_catalog_matches_the_cli() {
        verify_catalog().unwrap();
    }

    #[test]
    fn every_visible_host_command_and_option_has_help() {
        fn verify(command: &Command, path: &str) {
            assert!(
                command.get_about().or(command.get_long_about()).is_some(),
                "{path} needs a description"
            );
            for option in command
                .get_arguments()
                .filter(|arg| !arg.is_positional() && !arg.is_hide_set())
            {
                assert!(
                    option.get_help().or(option.get_long_help()).is_some(),
                    "{path}: {} needs a description",
                    option.get_id()
                );
            }
            for child in command
                .get_subcommands()
                .filter(|child| !child.is_hide_set())
            {
                verify(child, &format!("{path} {}", child.get_name()));
            }
        }
        verify(&Cli::command(), "guildbotics");
    }

    #[test]
    fn help_shows_defaults_required_and_repeatable() {
        let recall = gb_server::member::usage("memory recall");
        for expected in [
            "[default: 20; 1<=x<=200]",
            "[default: json]",
            "[required]",
            "Literal search query; repeat for OR matching.",
            "Person ID or name of the member. [required]",
        ] {
            assert!(recall.contains(expected), "missing {expected} in {recall}");
        }
        let help = Cli::command()
            .find_subcommand("diagnostics")
            .unwrap()
            .find_subcommand("system")
            .unwrap()
            .clone()
            .render_long_help()
            .to_string();
        assert!(help.contains("--limit <LIMIT>") && help.contains("[default: 50]"));
    }
}
