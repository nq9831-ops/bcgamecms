package dev.bcgame.ui

import androidx.compose.foundation.layout.padding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.ArrowBack
import androidx.compose.material.icons.outlined.Home
import androidx.compose.material.icons.outlined.List
import androidx.compose.material.icons.outlined.Star
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.navigation.NavDestination
import androidx.navigation.NavGraph.Companion.findStartDestination
import androidx.navigation.NavHostController
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.currentBackStackEntryAsState
import androidx.navigation.compose.rememberNavController
import androidx.navigation.NavDestination.Companion.hasRoute
import androidx.navigation.toRoute
import dev.bcgame.R
import dev.bcgame.config.SecureConfig
import dev.bcgame.ui.theme.BcgameTheme
import kotlinx.serialization.Serializable

@Serializable
private data object LoginRoute

@Serializable
private data object LobbyRoute

@Serializable
private data object WalletRoute

@Serializable
private data object RecordsRoute

@Serializable
private data class GameDetailRoute(val gameId: String)

@Composable
fun AppRoot(config: SecureConfig) {
    BcgameTheme {
        AppNavigation(config)
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun AppNavigation(config: SecureConfig) {
    val navController = rememberNavController()
    val backStackEntry by navController.currentBackStackEntryAsState()
    val destination = backStackEntry?.destination
    val showNavigation = destination.isRoute<LobbyRoute>() ||
        destination.isRoute<WalletRoute>() ||
        destination.isRoute<RecordsRoute>()
    val isLogin = destination.isRoute<LoginRoute>()
    val title = when {
        destination.isRoute<LobbyRoute>() -> stringResource(R.string.lobby_title)
        destination.isRoute<WalletRoute>() -> stringResource(R.string.wallet_title)
        destination.isRoute<RecordsRoute>() -> stringResource(R.string.records_title)
        destination.isRoute<GameDetailRoute>() -> stringResource(R.string.game_detail_title)
        else -> stringResource(R.string.login_title)
    }

    Scaffold(
        containerColor = MaterialTheme.colorScheme.background,
        topBar = {
            if (!isLogin) {
                TopAppBar(
                    title = { Text(title) },
                    navigationIcon = {
                        if (!showNavigation) {
                            IconButton(onClick = { navController.popBackStack() }) {
                                Icon(
                                    imageVector = Icons.AutoMirrored.Outlined.ArrowBack,
                                    contentDescription = stringResource(R.string.back),
                                )
                            }
                        }
                    },
                    colors = TopAppBarDefaults.topAppBarColors(
                        containerColor = MaterialTheme.colorScheme.background,
                        titleContentColor = MaterialTheme.colorScheme.onBackground,
                    ),
                )
            }
        },
        bottomBar = {
            if (showNavigation) {
                BottomNavigation(
                    selected = when {
                        destination.isRoute<WalletRoute>() -> BottomDestination.WALLET
                        destination.isRoute<RecordsRoute>() -> BottomDestination.RECORDS
                        else -> BottomDestination.LOBBY
                    },
                    onSelect = { navController.navigateBottom(it) },
                )
            }
        },
    ) { innerPadding ->
        NavHost(
            navController = navController,
            startDestination = LoginRoute,
            modifier = Modifier.padding(innerPadding),
        ) {
            composable<LoginRoute> {
                LoginScreen(
                    configured = config.isConfigured,
                    onEnterPreview = {
                        navController.navigate(LobbyRoute) {
                            popUpTo<LoginRoute> { inclusive = true }
                            launchSingleTop = true
                        }
                    },
                )
            }
            composable<LobbyRoute> {
                LobbyScreen(onOpenGame = { gameId -> navController.navigate(GameDetailRoute(gameId)) })
            }
            composable<WalletRoute> { WalletScreen() }
            composable<RecordsRoute> { RecordsScreen() }
            composable<GameDetailRoute> { entry ->
                GameDetailScreen(gameId = entry.toRoute<GameDetailRoute>().gameId)
            }
        }
    }
}

private inline fun <reified T : Any> NavDestination?.isRoute(): Boolean = this?.hasRoute(T::class) == true

private enum class BottomDestination(val labelRes: Int, val icon: ImageVector) {
    LOBBY(R.string.nav_lobby, Icons.Outlined.Home),
    WALLET(R.string.nav_wallet, Icons.Outlined.Star),
    RECORDS(R.string.nav_records, Icons.Outlined.List),
}

@Composable
private fun BottomNavigation(
    selected: BottomDestination,
    onSelect: (BottomDestination) -> Unit,
) {
    NavigationBar(
        containerColor = MaterialTheme.colorScheme.surface,
        tonalElevation = androidx.compose.ui.unit.Dp.Hairline,
    ) {
        BottomDestination.entries.forEach { destination ->
            NavigationBarItem(
                selected = destination == selected,
                onClick = { onSelect(destination) },
                icon = { Icon(destination.icon, contentDescription = null) },
                label = { Text(stringResource(destination.labelRes)) },
            )
        }
    }
}

private fun NavHostController.navigateBottom(destination: BottomDestination) {
    val route = when (destination) {
        BottomDestination.LOBBY -> LobbyRoute
        BottomDestination.WALLET -> WalletRoute
        BottomDestination.RECORDS -> RecordsRoute
    }
    navigate(route) {
        popUpTo(graph.findStartDestination().id) { saveState = true }
        launchSingleTop = true
        restoreState = true
    }
}
